package cmd

import (
	"errors"
	"net/http"
	"os"
	"strconv"

	"github.com/bosbase/bosbase-enterprise/apis"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/mailsvc"
	"github.com/bosbase/bosbase-enterprise/s3gateway"
	"github.com/spf13/cobra"
)

// NewServeCommand creates and returns new command responsible for
// starting the default BosBase web server.
func NewServeCommand(app core.App, showStartBanner bool) *cobra.Command {
	var allowedOrigins []string
	var httpAddr string
	var httpsAddr string
	var s3 s3gateway.Config
	var mail mailsvc.Config
	var mailDisabled bool

	command := &cobra.Command{
		Use:          "serve [domain(s)]",
		Args:         cobra.ArbitraryArgs,
		Short:        "Starts the web server (default to 127.0.0.1:8090 if no domain is specified)",
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			// set default listener addresses if at least one domain is specified
			if len(args) > 0 {
				if httpAddr == "" {
					httpAddr = "0.0.0.0:80"
				}
				if httpsAddr == "" {
					httpsAddr = "0.0.0.0:443"
				}
			} else {
				if httpAddr == "" {
					httpAddr = "127.0.0.1:8090"
				}
			}

			if s3.Addr == "" {
				s3.Addr = os.Getenv("S3_ADDR")
			}
			if s3.PublicEndpoint == "" {
				s3.PublicEndpoint = os.Getenv("S3_PUBLIC_ENDPOINT")
			}
			s3gateway.Register(app, s3gateway.NewStore(app), s3)

			if os.Getenv("MAIL_ENABLE") != "" {
				if v, err := strconv.ParseBool(os.Getenv("MAIL_ENABLE")); err == nil && !v {
					mailDisabled = true
				}
			}
			if !mailDisabled {
				mailEnv := func(dst *string, name string) {
					if *dst == "" {
						*dst = os.Getenv(name)
					}
				}
				mailEnv(&mail.Addr, "MAIL_SMTP_ADDR")
				mailEnv(&mail.Hostname, "MAIL_HOSTNAME")
				mailEnv(&mail.CertFile, "MAIL_CERT")
				mailEnv(&mail.KeyFile, "MAIL_KEY")
				mailEnv(&mail.Dir, "MAIL_DIR")
				mailEnv(&mail.PublicIP, "MAIL_PUBLIC_IP")
				if v, err := strconv.ParseBool(os.Getenv("MAIL_USER_ACCESS")); err == nil && v {
					mail.AllowUsers = true
				}
				if mail.SendPerHour == 0 {
					if n, err := strconv.Atoi(os.Getenv("MAIL_SEND_PER_HOUR")); err == nil {
						mail.SendPerHour = n
					}
				}
				if mail.MaxAddresses == 0 {
					if n, err := strconv.Atoi(os.Getenv("MAIL_MAX_ADDRESSES")); err == nil && n != 0 {
						mail.MaxAddresses = n
					}
				}
				mailsvc.Register(app, mail)
			}

			err := apis.Serve(app, apis.ServeConfig{
				HttpAddr:           httpAddr,
				HttpsAddr:          httpsAddr,
				ShowStartBanner:    showStartBanner,
				AllowedOrigins:     allowedOrigins,
				CertificateDomains: args,
			})

			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}

			return err
		},
	}

	command.PersistentFlags().StringSliceVar(
		&allowedOrigins,
		"origins",
		[]string{"*"},
		"CORS allowed domain origins list",
	)

	command.PersistentFlags().StringVar(
		&httpAddr,
		"http",
		"",
		"TCP address to listen for the HTTP server\n(if domain args are specified - default to 0.0.0.0:80, otherwise - default to 127.0.0.1:8090)",
	)

	command.PersistentFlags().StringVar(
		&httpsAddr,
		"https",
		"",
		"TCP address to listen for the HTTPS server\n(if domain args are specified - default to 0.0.0.0:443, otherwise - default to empty string, aka. no TLS)\nThe incoming HTTP traffic also will be auto redirected to the HTTPS version",
	)

	command.PersistentFlags().StringVar(
		&s3.Addr,
		"s3",
		"",
		"TCP address of the built-in S3 server, eg. :9000\n(enabled by default on 127.0.0.1:9000, use \"off\" to disable it, can also be set with the S3_ADDR env variable)",
	)

	command.PersistentFlags().StringVar(
		&s3.PublicEndpoint,
		"s3-endpoint",
		"",
		"Public URL of the S3 server used in the presigned URLs and the built-in storage provider, eg. https://s3.example.com\n(can also be set with the S3_PUBLIC_ENDPOINT env variable)",
	)

	command.PersistentFlags().StringVar(
		&s3.Dir,
		"s3-dir",
		"",
		"Directory of the S3 buckets and objects (default to <data dir>/s3)",
	)

	command.PersistentFlags().StringVar(&s3.Region, "s3-region", "", "Region reported by the S3 server (default to us-east-1)")
	command.PersistentFlags().StringVar(&s3.CertFile, "s3-cert", "", "TLS certificate file of the S3 server")
	command.PersistentFlags().StringVar(&s3.KeyFile, "s3-key", "", "TLS private key file of the S3 server")
	command.PersistentFlags().StringVar(&s3.VirtualDomain, "s3-domain", "", "Domain enabling the virtual-hosted style requests (bucket.<domain>)")
	command.PersistentFlags().BoolVar(&s3.Sidecar, "s3-sidecar", false, "Keep the S3 object metadata in a sidecar directory instead of the extended attributes (automatic when the filesystem has no xattr support)")
	command.PersistentFlags().BoolVar(&s3.Fsync, "s3-fsync", false, "Flush the uploaded objects to the disk before acknowledging them")

	command.PersistentFlags().BoolVar(&mailDisabled, "mail-disable", false, "Disable the built-in mail service (can also be set with MAIL_ENABLE=false)")
	command.PersistentFlags().BoolVar(&mail.AllowUsers, "mail-users", false, "Open the mail API to the regular users (by default only superusers can use it, can also be set with MAIL_USER_ACCESS=true)")
	command.PersistentFlags().StringVar(&mail.Addr, "mail-smtp", "", "TCP address of the inbound SMTP server of the built-in mail service (default :25, \"off\" to only send mail, can also be set with MAIL_SMTP_ADDR)")
	command.PersistentFlags().StringVar(&mail.Hostname, "mail-hostname", "", "Host name of the mail server: the MX host, announced in EHLO, should match the reverse DNS (can also be set with MAIL_HOSTNAME)")
	command.PersistentFlags().StringVar(&mail.CertFile, "mail-cert", "", "TLS certificate file of the SMTP server (a self-signed one is generated by default)")
	command.PersistentFlags().StringVar(&mail.KeyFile, "mail-key", "", "TLS private key file of the SMTP server")
	command.PersistentFlags().StringVar(&mail.Dir, "mail-dir", "", "Directory of the raw messages (default to <data dir>/mail)")
	command.PersistentFlags().StringVar(&mail.PublicIP, "mail-public-ip", "", "Public IP of the server, shown in the DNS records to create (can also be set with MAIL_PUBLIC_IP)")
	command.PersistentFlags().IntVar(&mail.SendPerHour, "mail-send-per-hour", 0, "Messages a user can send per hour (default 100, negative: unlimited)")

	return command
}
