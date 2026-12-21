package imsvc

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
)

// End to end encrypted one to one chats.
//
// The server is a blind key directory and a ciphertext relay. It never sees a private key or a plaintext, and it does
// not implement the cryptography: the clients run an X3DH / PQXDH key agreement and a Double Ratchet (the Signal
// protocol, the one of WhatsApp; OMEMO, XEP-0384, is the same design for XMPP) with a vetted library. What the
// server does:
//
//   - stores the public key bundle of every device of a user: identity key, signed prekey (with its signature) and a
//     stock of one-time prekeys. The key values are opaque base64 strings (so any Signal-compatible library, and
//     the post quantum keys, fit); the clients verify the signatures, as the server isn't trusted.
//   - hands a bundle to a user who wants to start a session, consuming one one-time prekey per device atomically
//     (DELETE ... FOR UPDATE SKIP LOCKED: two concurrent fetches never get the same key). When the one-time prekeys
//     are exhausted the bundle has none and the signed prekey is the last resort, as X3DH defines. Fetches are
//     budgeted per user and per pair of users, so nobody can drain the prekeys of somebody else.
//   - tells a device when its stock is low, and the contacts when an identity key changed or a device was added or
//     removed (the clients show "safety number changed").
//   - relays the messages of an encrypted conversation: the body is a ciphertext envelope, validated for its structure
//     only. An encrypted conversation has no previews, no metadata, no server side reactions.

const (
	MaxDevices          = 10
	MaxPreKeysPerUpload = 100
	MaxPreKeysPerDevice = 200
	LowPreKeys          = 10
	maxKeyChars         = 4096 // a post quantum public key is about 2200 characters in base64
	maxExtraBytes       = 8192
	maxEnvelopeKeys     = 50
	maxEnvelopeData     = 8192
)

// Budgets of the bundle fetches (variables: IM_E2EE_* settings, see apis/im.go).
var (
	BundlesPerHour          = 200 // per user
	BundlesPerTargetPerHour = 20  // per user and target
	DeviceUploadsPerHour    = 60
)

// SignedPreKey is a signed prekey of a device.
type SignedPreKey struct {
	Id        int    `json:"id"`
	Key       string `json:"key"`
	Signature string `json:"signature"`
}

// PreKey is a one-time prekey.
type PreKey struct {
	Id  int    `json:"id"`
	Key string `json:"key"`
}

// DeviceInput is what a device uploads. Extra holds the additional opaque keys of some schemes (eg. a Kyber prekey
// for PQXDH, or a separate signing key).
type DeviceInput struct {
	IdentityKey  string         `json:"identityKey"`
	SignedPreKey SignedPreKey   `json:"signedPreKey"`
	PreKeys      []PreKey       `json:"preKeys"`
	Extra        map[string]any `json:"extra"`
}

// Bundle is the key bundle of a device, to start a session with it. PreKey is nil when the one-time prekeys of the
// device are exhausted.
type Bundle struct {
	User            string          `json:"user"`
	Device          int             `json:"device"`
	IdentityKey     string          `json:"identityKey"`
	SignedPreKey    SignedPreKey    `json:"signedPreKey"`
	PreKey          *PreKey         `json:"preKey,omitempty"`
	Extra           json.RawMessage `json:"extra"`
	IdentityChanged string          `json:"identityChanged,omitempty"`
}

// DeviceInfo describes a device of the user.
type DeviceInfo struct {
	Device          int    `db:"device" json:"device"`
	IdentityKey     string `db:"identityKey" json:"identityKey"`
	PreKeys         int    `db:"preKeys" json:"preKeys"`
	Updated         string `db:"updated" json:"updated"`
	IdentityChanged string `db:"identityChanged" json:"identityChanged,omitempty"`
}

func validBase64(v string, max int) bool {
	if v == "" || len(v) > max {
		return false
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(v); err == nil && len(b) > 0 {
			return true
		}
	}
	return false
}

func validDeviceId(d int) bool { return d >= 1 && d <= 1<<31-1 }

func validKeyId(id int) bool { return id >= 0 && id <= 1<<31-1 }

func validatePreKeys(keys []PreKey) error {
	if len(keys) > MaxPreKeysPerUpload {
		return newErr(ErrBadRequest, fmt.Sprintf("At most %d one-time prekeys per request.", MaxPreKeysPerUpload))
	}
	seen := map[int]bool{}
	for _, k := range keys {
		if !validKeyId(k.Id) || !validBase64(k.Key, maxKeyChars) || seen[k.Id] {
			return newErr(ErrBadRequest, "A one-time prekey needs a unique id and a base64 key.")
		}
		seen[k.Id] = true
	}
	return nil
}

// ValidateEnvelope checks the structure of the ciphertext envelope of an encrypted conversation (it can't check the
// cryptography):
//
//	{"v":1, "alg":"signal", "sender":<device id>,
//	 "keys":[{"device":<recipient device id>, "type":"prekey"|"msg", "data":"<base64>"}, ...],
//	 "payload":"<base64, optional>"}
//
// keys has one entry per recipient device (also the other devices of the sender): with the Signal protocol data is the
// whole ciphertext for that device, with OMEMO it is the wrapped message key and payload the shared ciphertext.
func ValidateEnvelope(body string) error {
	bad := func(why string) error {
		return newErr(ErrBadRequest, "This conversation is end to end encrypted: send a ciphertext envelope "+
			`{"v":1,"sender":<device>,"keys":[{"device":<device>,"type":"prekey|msg","data":"<base64>"}],"payload":"<base64>"} (`+why+").")
	}
	var env struct {
		V       int    `json:"v"`
		Alg     string `json:"alg"`
		Sender  int    `json:"sender"`
		Payload string `json:"payload"`
		Keys    []struct {
			Device int    `json:"device"`
			Type   string `json:"type"`
			Data   string `json:"data"`
		} `json:"keys"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		return bad("the body is not a JSON object")
	}
	switch {
	case env.V != 1:
		return bad("v must be 1")
	case len(env.Alg) > 64:
		return bad("alg is too long")
	case !validDeviceId(env.Sender):
		return bad("sender must be the device id")
	case len(env.Keys) == 0 || len(env.Keys) > maxEnvelopeKeys:
		return bad(fmt.Sprintf("keys needs 1 to %d entries", maxEnvelopeKeys))
	case env.Payload != "" && !validBase64(env.Payload, MaxBodyBytes):
		return bad("payload must be base64")
	}
	for _, k := range env.Keys {
		if !validDeviceId(k.Device) || (k.Type != "prekey" && k.Type != "msg") || !validBase64(k.Data, maxEnvelopeData) {
			return bad("every key needs a device, a type prekey or msg and base64 data")
		}
	}
	return nil
}

// notifyDevices tells the contacts of a user that the devices (or an identity key) of the user changed, so the
// clients fetch the bundles again and show the safety number warning.
func (s *Service) notifyDevices(user, event string, device int) {
	s.Hub.Publish(s.contacts(user), Event{"type": event, "user": user, "device": device})
}

// PutDevice registers a device or replaces its keys. A different identity key than the registered one is a new
// identity: the one-time prekeys are dropped and the contacts are told.
func (s *Service) PutDevice(user string, device int, in DeviceInput) (*DeviceInfo, error) {
	if !validDeviceId(device) {
		return nil, newErr(ErrBadRequest, "device must be a number between 1 and 2147483647.")
	}
	if !validBase64(in.IdentityKey, maxKeyChars) || !validKeyId(in.SignedPreKey.Id) ||
		!validBase64(in.SignedPreKey.Key, maxKeyChars) || !validBase64(in.SignedPreKey.Signature, maxKeyChars) {
		return nil, newErr(ErrBadRequest, "identityKey and signedPreKey {id, key, signature} are required (base64).")
	}
	if err := validatePreKeys(in.PreKeys); err != nil {
		return nil, err
	}
	extra := "{}"
	if len(in.Extra) > 0 {
		raw, err := json.Marshal(in.Extra)
		if err != nil || len(raw) > maxExtraBytes {
			return nil, newErr(ErrBadRequest, fmt.Sprintf("extra must be a JSON object of at most %d bytes.", maxExtraBytes))
		}
		extra = string(raw)
	}
	if err := s.limit(user, "e2ee_put", DeviceUploadsPerHour, time.Hour); err != nil {
		return nil, err
	}

	var isNew, identityChanged bool
	err := s.app.RunInTransaction(func(tx core.App) error {
		var old string
		oldErr := tx.DB().NewQuery(`SELECT [[identityKey]] FROM {{_im_e2ee_devices}} WHERE [[user]] = {:u} AND [[device]] = {:d} FOR UPDATE`).
			Bind(dbx.Params{"u": user, "d": device}).Row(&old)
		isNew = oldErr != nil
		identityChanged = !isNew && old != in.IdentityKey

		if isNew {
			var n int
			_ = tx.DB().NewQuery(`SELECT COUNT(*) FROM {{_im_e2ee_devices}} WHERE [[user]] = {:u}`).Bind(dbx.Params{"u": user}).Row(&n)
			if n >= MaxDevices {
				return newErr(ErrBadRequest, fmt.Sprintf("At most %d devices per user: remove one first.", MaxDevices))
			}
		}
		if identityChanged {
			if _, err := tx.DB().NewQuery(`DELETE FROM {{_im_e2ee_prekeys}} WHERE [[user]] = {:u} AND [[device]] = {:d}`).Bind(dbx.Params{"u": user, "d": device}).Execute(); err != nil {
				return err
			}
		}
		if _, err := tx.DB().NewQuery(`INSERT INTO {{_im_e2ee_devices}} ([[user]], [[device]], [[identityKey]], [[signedPreKeyId]], [[signedPreKey]], [[signedPreKeySig]], [[extra]], [[identityChanged]])
			VALUES ({:u}, {:d}, {:ik}, {:sid}, {:sk}, {:sig}, {:extra}::jsonb, NULL)
			ON CONFLICT ([[user]], [[device]]) DO UPDATE SET [[identityKey]] = EXCLUDED.[[identityKey]], [[signedPreKeyId]] = EXCLUDED.[[signedPreKeyId]],
				[[signedPreKey]] = EXCLUDED.[[signedPreKey]], [[signedPreKeySig]] = EXCLUDED.[[signedPreKeySig]], [[extra]] = EXCLUDED.[[extra]],
				[[identityChanged]] = CASE WHEN {:changed} THEN NOW() ELSE {{_im_e2ee_devices}}.[[identityChanged]] END, [[updated]] = NOW()`).
			Bind(dbx.Params{"u": user, "d": device, "ik": in.IdentityKey, "sid": in.SignedPreKey.Id, "sk": in.SignedPreKey.Key,
				"sig": in.SignedPreKey.Signature, "extra": extra, "changed": identityChanged}).Execute(); err != nil {
			return err
		}
		return insertPreKeys(tx, user, device, in.PreKeys)
	})
	if err != nil {
		return nil, err
	}

	switch {
	case identityChanged:
		s.notifyDevices(user, "e2ee_identity_changed", device)
	case isNew:
		s.notifyDevices(user, "e2ee_devices_changed", device)
	}
	return s.deviceInfo(user, device)
}

func insertPreKeys(tx core.App, user string, device int, keys []PreKey) error {
	for _, k := range keys {
		if _, err := tx.DB().NewQuery(`INSERT INTO {{_im_e2ee_prekeys}} ([[user]], [[device]], [[keyId]], [[key]]) VALUES ({:u}, {:d}, {:id}, {:k})
			ON CONFLICT ([[user]], [[device]], [[keyId]]) DO UPDATE SET [[key]] = EXCLUDED.[[key]]`).
			Bind(dbx.Params{"u": user, "d": device, "id": k.Id, "k": k.Key}).Execute(); err != nil {
			return err
		}
	}
	var n int
	if err := tx.DB().NewQuery(`SELECT COUNT(*) FROM {{_im_e2ee_prekeys}} WHERE [[user]] = {:u} AND [[device]] = {:d}`).Bind(dbx.Params{"u": user, "d": device}).Row(&n); err != nil {
		return err
	}
	if n > MaxPreKeysPerDevice {
		return newErr(ErrBadRequest, fmt.Sprintf("A device keeps at most %d one-time prekeys.", MaxPreKeysPerDevice))
	}
	return nil
}

// AddPreKeys tops up the one-time prekeys of a device.
func (s *Service) AddPreKeys(user string, device int, keys []PreKey) (*DeviceInfo, error) {
	if len(keys) == 0 {
		return nil, newErr(ErrBadRequest, "preKeys is required.")
	}
	if err := validatePreKeys(keys); err != nil {
		return nil, err
	}
	if _, err := s.deviceInfo(user, device); err != nil {
		return nil, err
	}
	if err := s.limit(user, "e2ee_put", DeviceUploadsPerHour, time.Hour); err != nil {
		return nil, err
	}
	if err := s.app.RunInTransaction(func(tx core.App) error { return insertPreKeys(tx, user, device, keys) }); err != nil {
		return nil, err
	}
	return s.deviceInfo(user, device)
}

const deviceSelect = `SELECT d.[[device]], d.[[identityKey]], ` +
	`(SELECT COUNT(*) FROM {{_im_e2ee_prekeys}} p WHERE p.[[user]] = d.[[user]] AND p.[[device]] = d.[[device]]) AS [[preKeys]], ` +
	`COALESCE(to_char(d.[[updated]] AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), '') AS [[updated]], ` +
	`COALESCE(to_char(d.[[identityChanged]] AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), '') AS [[identityChanged]] ` +
	`FROM {{_im_e2ee_devices}} d `

func (s *Service) deviceInfo(user string, device int) (*DeviceInfo, error) {
	var d DeviceInfo
	if err := s.db().NewQuery(deviceSelect + `WHERE d.[[user]] = {:u} AND d.[[device]] = {:d}`).Bind(dbx.Params{"u": user, "d": device}).One(&d); err != nil {
		return nil, newErr(ErrNotFound, "Device not found.")
	}
	return &d, nil
}

// Devices lists the encrypted chat devices of the user with the number of one-time prekeys left (upload more when
// it is low).
func (s *Service) Devices(user string) ([]DeviceInfo, error) {
	var out []DeviceInfo
	if err := s.db().NewQuery(deviceSelect + `WHERE d.[[user]] = {:u} ORDER BY d.[[device]]`).Bind(dbx.Params{"u": user}).All(&out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []DeviceInfo{}
	}
	return out, nil
}

// RemoveDevice unregisters a device (lost phone): its keys are deleted and the contacts are told.
func (s *Service) RemoveDevice(user string, device int) error {
	res, err := s.db().NewQuery(`DELETE FROM {{_im_e2ee_devices}} WHERE [[user]] = {:u} AND [[device]] = {:d}`).Bind(dbx.Params{"u": user, "d": device}).Execute()
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(ErrNotFound, "Device not found.")
	}
	_, _ = s.db().NewQuery(`DELETE FROM {{_im_e2ee_prekeys}} WHERE [[user]] = {:u} AND [[device]] = {:d}`).Bind(dbx.Params{"u": user, "d": device}).Execute()
	s.notifyDevices(user, "e2ee_devices_changed", device)
	return nil
}

// Bundles returns the key bundles of the devices of a user, to start (or update) the sessions with them. One
// one-time prekey of every device is consumed. exclude skips a device (your own, when you fetch your own bundles).
func (s *Service) Bundles(viewer, target string, exclude int) ([]Bundle, error) {
	if s.findUser(target) == nil {
		return nil, newErr(ErrNotFound, "User not found.")
	}
	if target != viewer && (s.isBlocked(target, viewer) || s.isBlocked(viewer, target)) {
		return nil, newErr(ErrBlocked, "You can't start an encrypted chat with this user.")
	}
	// budgets: nobody can drain the one-time prekeys of a user by fetching their bundles again and again
	if err := s.limit(viewer, "e2ee_bundle", BundlesPerHour, time.Hour); err != nil {
		return nil, err
	}
	if err := s.limit(viewer+"|"+target, "e2ee_pair", BundlesPerTargetPerHour, time.Hour); err != nil {
		return nil, err
	}

	var devs []struct {
		Device          int    `db:"device"`
		IdentityKey     string `db:"identityKey"`
		SignedPreKeyId  int    `db:"signedPreKeyId"`
		SignedPreKey    string `db:"signedPreKey"`
		SignedPreKeySig string `db:"signedPreKeySig"`
		Extra           string `db:"extra"`
		IdentityChanged string `db:"identityChanged"`
	}
	if err := s.db().NewQuery(`SELECT [[device]], [[identityKey]], [[signedPreKeyId]], [[signedPreKey]], [[signedPreKeySig]], [[extra]]::text AS [[extra]], ` +
		ts("[[identityChanged]]") + ` AS [[identityChanged]] FROM {{_im_e2ee_devices}} WHERE [[user]] = {:u} ORDER BY [[device]]`).
		Bind(dbx.Params{"u": target}).All(&devs); err != nil {
		return nil, err
	}

	out := make([]Bundle, 0, len(devs))
	for _, d := range devs {
		if exclude > 0 && d.Device == exclude && viewer == target {
			continue
		}
		b := Bundle{User: target, Device: d.Device, IdentityKey: d.IdentityKey, IdentityChanged: d.IdentityChanged,
			SignedPreKey: SignedPreKey{Id: d.SignedPreKeyId, Key: d.SignedPreKey, Signature: d.SignedPreKeySig}, Extra: json.RawMessage("{}")}
		if json.Valid([]byte(d.Extra)) {
			b.Extra = json.RawMessage(d.Extra)
		}
		// atomic: a one-time prekey is handed out once, concurrent fetches skip the locked row
		var pk PreKey
		err := s.db().NewQuery(`DELETE FROM {{_im_e2ee_prekeys}} WHERE [[id]] = (
				SELECT [[id]] FROM {{_im_e2ee_prekeys}} WHERE [[user]] = {:u} AND [[device]] = {:d} ORDER BY [[keyId]] LIMIT 1 FOR UPDATE SKIP LOCKED)
			RETURNING [[keyId]] AS [[id]], [[key]]`).Bind(dbx.Params{"u": target, "d": d.Device}).One(&pk)
		if err == nil {
			b.PreKey = &pk
			var left int
			_ = s.db().NewQuery(`SELECT COUNT(*) FROM {{_im_e2ee_prekeys}} WHERE [[user]] = {:u} AND [[device]] = {:d}`).Bind(dbx.Params{"u": target, "d": d.Device}).Row(&left)
			if left < LowPreKeys {
				s.Hub.Publish([]string{target}, Event{"type": "e2ee_prekeys_low", "device": d.Device, "remaining": left})
			}
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Device < out[j].Device })
	return out, nil
}

// PurgeE2EE removes the keys of a deleted user.
func (s *Service) purgeE2EE(tx core.App, user string) error {
	for _, q := range []string{
		`DELETE FROM {{_im_e2ee_prekeys}} WHERE [[user]] = {:u}`,
		`DELETE FROM {{_im_e2ee_devices}} WHERE [[user]] = {:u}`,
	} {
		if _, err := tx.DB().NewQuery(q).Bind(dbx.Params{"u": user}).Execute(); err != nil {
			return err
		}
	}
	return nil
}
