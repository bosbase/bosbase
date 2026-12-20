package mailsvc

import (
	"bytes"
	"crypto"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"

	"github.com/emersion/go-msgauth/dkim"
)

var dkimHeaderKeys = []string{
	"From", "To", "Cc", "Subject", "Date", "Message-ID", "In-Reply-To", "References", "MIME-Version", "Content-Type", "Content-Transfer-Encoding",
}

func parseSigner(privateBase64 string) (crypto.Signer, error) {
	der, err := base64.StdEncoding.DecodeString(privateBase64)
	if err != nil {
		return nil, err
	}
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, err
	}
	s, ok := k.(crypto.Signer)
	if !ok {
		return nil, errors.New("the DKIM key can't sign")
	}
	return s, nil
}

// Sign returns the message with a DKIM-Signature header of the domain.
func (s *Store) Sign(raw []byte, d *Domain) ([]byte, error) {
	priv, err := s.PrivateKey(d)
	if err != nil {
		return nil, err
	}
	signer, err := parseSigner(priv)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	err = dkim.Sign(&out, bytes.NewReader(raw), &dkim.SignOptions{
		Domain:                 d.Domain,
		Selector:               d.Selector,
		Signer:                 signer,
		HeaderCanonicalization: dkim.CanonicalizationRelaxed,
		BodyCanonicalization:   dkim.CanonicalizationRelaxed,
		HeaderKeys:             dkimHeaderKeys,
	})
	if err != nil {
		return nil, fmt.Errorf("dkim: %w", err)
	}
	return out.Bytes(), nil
}

// DKIMRecord returns the TXT record value to publish for the domain.
func DKIMRecord(d *Domain) string {
	return "v=DKIM1; k=rsa; p=" + d.DKIMPublic
}
