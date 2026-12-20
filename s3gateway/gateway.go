package s3gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"dbx"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/versity/versitygw/auth"

	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/versity/versitygw/backend/meta"
	"github.com/versity/versitygw/backend/posix"
	"github.com/versity/versitygw/embedgw"
)

const (
	// DefaultMaxConnections and DefaultMaxRequests bound the concurrent load of the gateway.
	DefaultMaxConnections = 250000
	DefaultMaxRequests    = 100000

	// DefaultAddr is the listen address of the S3 server when none is configured.
	DefaultAddr = "127.0.0.1:9000"

	// DefaultBucket is the bucket of the built-in storage provider.
	DefaultBucket = "bosbase"

	// ProviderName is the name of the shared storage provider pointing to the built-in S3 server.
	ProviderName = "bosbase-s3"

	// EnvRootAccess and EnvRootSecret optionally set the root credentials
	// (otherwise random ones are generated once and stored in the database).
	EnvRootAccess = "S3_ROOT_ACCESS_KEY"
	EnvRootSecret = "S3_ROOT_SECRET_KEY"
)

// Config is the configuration of the built-in S3 server.
type Config struct {
	// Addr is the listen address, eg. ":9000". It defaults to DefaultAddr and
	// the server is disabled with "off".
	Addr string
	// PublicEndpoint is the URL clients use to reach the server (eg. https://s3.example.com).
	// It is the endpoint of the built-in storage provider and the base of the presigned URLs:
	// it defaults to the listen address, which is only reachable from the BosBase host itself.
	PublicEndpoint string
	// Dir is the directory holding the buckets (defaults to <data dir>/s3).
	Dir string
	// Region is the S3 region reported by the server (defaults to us-east-1).
	Region string
	// CertFile and KeyFile enable TLS when both are set.
	CertFile string
	KeyFile  string
	// VirtualDomain enables the virtual-hosted style requests (bucket.<domain>).
	VirtualDomain string
	// Sidecar stores the object metadata in a sidecar directory instead of the extended
	// attributes (automatic when the filesystem doesn't support the extended attributes).
	Sidecar bool
	// Fsync flushes the objects to the disk before acknowledging the uploads.
	Fsync bool
}

// Status describes the running server.
type Status struct {
	Running    bool
	Addr       string
	Dir        string
	Region     string
	TLS        bool
	RootAccess string
	// Metadata is "xattr" or "sidecar".
	Metadata string
	// PublicURL is the address of the server for the clients (see Endpoint).
	PublicURL string
	// LocalURL is the address of the server for the processes of the same host.
	LocalURL string
}

var (
	current atomic.Pointer[Status]
	rootKey atomic.Pointer[[2]string]
)

// CurrentStatus returns the status of the server (nil when it is disabled).
func CurrentStatus() *Status { return current.Load() }

// ServerEndpoint returns the address BosBase uses for its own calls (uploads, downloads, deletions) to the
// S3 server it runs: the local address, so the traffic doesn't leave the host and doesn't depend on the public
// endpoint (a reverse proxy, a CDN such as Cloudflare...) that is only meant for the clients and the URLs given to
// them. It is empty when this process doesn't run the server, or when TLS is enabled (the certificate matches the
// public host name, not the local address): the endpoint of the storage provider is used then.
func ServerEndpoint() string {
	st := current.Load()
	if st == nil || st.TLS {
		return ""
	}
	return st.LocalURL
}

// RootCredentials returns the root access and secret keys (empty when the server is disabled).
func RootCredentials() (access, secret string) {
	if k := rootKey.Load(); k != nil {
		return k[0], k[1]
	}
	return "", ""
}

// ResolveAddr returns the listen address to use: the default one when addr is empty
// and "" (disabled) for "off" and its aliases.
func ResolveAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	switch strings.ToLower(addr) {
	case "":
		return DefaultAddr
	case "off", "false", "disabled", "disable", "none", "0":
		return ""
	}
	return addr
}

// Endpoint returns the URL of the server for the clients running on the same host
// (or the public endpoint when configured).
func Endpoint(addr string, tls bool, public string) string {
	if public = strings.TrimRight(strings.TrimSpace(public), "/"); public != "" {
		return public
	}
	scheme := "http"
	if tls {
		scheme = "https"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return scheme + "://" + addr
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// Register starts the S3 server when the app starts serving and stops it on termination.
// The server is enabled by default (see ResolveAddr).
func Register(app core.App, store *Store, cfg Config) {
	cfg.Addr = ResolveAddr(cfg.Addr)
	if cfg.Addr == "" {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		go func() {
			if err := run(ctx, app, store, cfg); err != nil && !errors.Is(err, context.Canceled) {
				app.Logger().Error("The S3 server stopped", "error", err)
			}
			current.Store(nil)
		}()
		return e.Next()
	})

	app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error {
		cancel()
		return e.Next()
	})
}

// Run runs the S3 server until ctx is cancelled (Register runs it when the app starts serving).
func Run(ctx context.Context, app core.App, store *Store, cfg Config) error {
	cfg.Addr = ResolveAddr(cfg.Addr)
	if cfg.Addr == "" {
		return errors.New("the S3 server is disabled")
	}
	defer current.Store(nil)
	return run(ctx, app, store, cfg)
}

func run(ctx context.Context, app core.App, store *Store, cfg Config) error {
	dir := cfg.Dir
	if dir == "" {
		dir = filepath.Join(app.DataDir(), "s3")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("failed to create the S3 directory: %w", err)
	}

	access, secret := os.Getenv(EnvRootAccess), os.Getenv(EnvRootSecret)
	if access == "" || secret == "" {
		access, secret, err = store.LoadOrCreateRoot()
		if err != nil {
			return fmt.Errorf("failed to load the S3 root credentials: %w", err)
		}
	}
	if core.EncryptionKey(app) == "" {
		app.Logger().Warn("The S3 secret keys are stored unencrypted: start BosBase with an encryption key (--encryptionEnv) to encrypt them at rest")
	}
	store.SetRoot(access, secret)
	rootKey.Store(&[2]string{access, secret})

	// the metadata (ACLs, content types...) are kept in extended attributes
	// when the filesystem supports them, otherwise in a sidecar directory
	var ms meta.MetadataStorer = meta.XattrMeta{}
	metaKind := "xattr"
	sidecarDir := ""
	if cfg.Sidecar || !supportsXattr(dir) {
		sidecarDir = filepath.Join(filepath.Dir(dir), filepath.Base(dir)+"-meta")
		if err := os.MkdirAll(sidecarDir, 0o750); err != nil {
			return fmt.Errorf("failed to create the S3 metadata directory: %w", err)
		}
		sc, err := meta.NewSideCar(sidecarDir)
		if err != nil {
			return err
		}
		ms, metaKind = sc, "sidecar"
	}

	// AbsolutePaths keeps the working directory of the BosBase process untouched
	opts := posix.PosixOpts{
		AbsolutePaths: true,
		Fsync:         cfg.Fsync,
		// the defaults of the versitygw command line
		Concurrency:         5000,
		IOBufferSize:        1 << 20,
		CopyObjectThreshold: 5 << 30,
		ObjectLockMode:      posix.ObjectLockMode("flock"),
	}
	// the objects are private to the user running BosBase
	opts.SetNewDirPerm(0o750)
	opts.SetNewFilePerm(0o640)
	if metaKind == "sidecar" {
		opts.SideCarDir = sidecarDir
	}
	be, err := posix.New(dir, ms, opts)
	if err != nil {
		return fmt.Errorf("failed to initialize the S3 storage: %w", err)
	}

	region := cfg.Region
	if region == "" {
		region = "us-east-1"
	}

	if err := ensureBucket(ctx, be, DefaultBucket, access); err != nil {
		return fmt.Errorf("failed to create the default bucket: %w", err)
	}
	endpoint := Endpoint(cfg.Addr, cfg.CertFile != "" && cfg.KeyFile != "", cfg.PublicEndpoint)
	if err := store.EnsureProvider(endpoint, region, access, secret); err != nil {
		// not fatal: the S3 server works without the storage provider entry
		app.Logger().Warn("Failed to register the built-in storage provider", "error", err)
	}

	status := &Status{
		Running:    true,
		Addr:       cfg.Addr,
		Dir:        dir,
		Region:     region,
		TLS:        cfg.CertFile != "" && cfg.KeyFile != "",
		RootAccess: access,
		Metadata:   metaKind,
		PublicURL:  endpoint,
		LocalURL:   Endpoint(cfg.Addr, cfg.CertFile != "" && cfg.KeyFile != "", ""),
	}
	current.Store(status)
	rawBackend.Store(&rawHolder{be: be})
	defer rawBackend.Store(nil)
	if err := store.SyncPublicBuckets(ctx); err != nil {
		app.Logger().Warn("Failed to apply the public access rules of the S3 server", "error", err)
	}
	app.Logger().Info("Starting the S3 server", "addr", cfg.Addr, "dir", dir, "metadata", metaKind)

	return embedgw.RunVersityGW(ctx, guardedBackend{Backend: be}, &embedgw.Config{
		RootUserAccess:    access,
		RootUserSecret:    secret,
		IAMService:        store,
		Region:            region,
		Ports:             []string{cfg.Addr},
		CertFile:          cfg.CertFile,
		KeyFile:           cfg.KeyFile,
		VirtualDomain:     cfg.VirtualDomain,
		MaxConnections:    DefaultMaxConnections,
		MaxRequests:       DefaultMaxRequests,
		MultipartMaxParts: 10000,
		HealthPath:        "/_s3_health",
		Quiet:             true,
	})
}

// supportsXattr reports whether the filesystem of dir supports what the xattr metadata store needs.
func supportsXattr(dir string) bool {
	return meta.XattrMeta{}.Test(dir) == nil
}

// WaitReady waits until the server is reported as running (used by the tests).
func WaitReady(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if CurrentStatus() != nil {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// ensureBucket creates the bucket (owned by the root account) when it doesn't exist.
func ensureBucket(ctx context.Context, be interface {
	HeadBucket(context.Context, *s3.HeadBucketInput) (*s3.HeadBucketOutput, error)
	CreateBucket(context.Context, *s3.CreateBucketInput, []byte) error
}, bucket, owner string) error {
	if _, err := be.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &bucket}); err == nil {
		return nil
	}

	acl, err := json.Marshal(auth.ACL{
		Owner: owner,
		Grantees: []auth.Grantee{{
			Permission: auth.PermissionFullControl,
			Access:     owner,
			Type:       types.TypeCanonicalUser,
		}},
	})
	if err != nil {
		return err
	}
	// the backend expects the fields the S3 handler always sets
	lockEnabled := false
	return be.CreateBucket(ctx, &s3.CreateBucketInput{
		Bucket:                     &bucket,
		ObjectOwnership:            types.ObjectOwnershipBucketOwnerEnforced,
		ObjectLockEnabledForBucket: &lockEnabled,
		CreateBucketConfiguration:  &types.CreateBucketConfiguration{},
	}, acl)
}

// EnsureProvider registers (or refreshes) the shared storage provider pointing to
// the built-in S3 server, so the storage API and the MCP storage tools use it by
// default. It becomes the default provider only when no other shared provider is
// the default; the settings changed by the superusers (enabled, default, public
// URL...) are never overwritten, users stay free to add third party providers.
func (s *Store) EnsureProvider(endpoint, region, access, secret string) error {
	encAccess, err := s.encrypt(access)
	if err != nil {
		return err
	}
	encSecret, err := s.encrypt(secret)
	if err != nil {
		return err
	}

	var id string
	err = s.app.DB().NewQuery(
		"SELECT [[id]] FROM {{_storage_providers}} WHERE [[owner]] = '' AND LOWER([[name]]) = LOWER({:name}) LIMIT 1",
	).Bind(dbx.Params{"name": ProviderName}).Row(&id)
	if err == nil && id != "" {
		_, err = s.app.DB().NewQuery(`
			UPDATE {{_storage_providers}}
			SET [[endpoint]] = {:endpoint}, [[region]] = {:region}, [[bucket]] = {:bucket}, [[accessKey]] = {:access},
			    [[secretKey]] = {:secret}, [[forcePathStyle]] = TRUE, [[updated]] = NOW()
			WHERE [[id]] = {:id}`).Bind(dbx.Params{
			"endpoint": endpoint, "region": region, "bucket": DefaultBucket,
			"access": encAccess, "secret": encSecret, "id": id,
		}).Execute()
		return err
	}
	if err != nil && !isNoRows(err) {
		return err
	}

	var defaults int
	if err := s.app.DB().NewQuery(
		"SELECT COUNT(*) FROM {{_storage_providers}} WHERE [[owner]] = '' AND [[isDefault]] = TRUE AND [[enabled]] = TRUE",
	).Row(&defaults); err != nil {
		return err
	}

	_, err = s.app.DB().NewQuery(`
		INSERT INTO {{_storage_providers}} ([[owner]], [[ownerCollection]], [[name]], [[type]], [[endpoint]], [[region]], [[bucket]], [[accessKey]], [[secretKey]], [[forcePathStyle]], [[isDefault]], [[enabled]])
		VALUES ('', '', {:name}, 's3', {:endpoint}, {:region}, {:bucket}, {:access}, {:secret}, TRUE, {:isDefault}, TRUE)`).Bind(dbx.Params{
		"name": ProviderName, "endpoint": endpoint, "region": region, "bucket": DefaultBucket,
		"access": encAccess, "secret": encSecret, "isDefault": defaults == 0,
	}).Execute()
	return err
}
