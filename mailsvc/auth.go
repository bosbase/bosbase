package mailsvc

import (
	"bytes"
	"context"
	"net"
	"strings"

	"blitiri.com.ar/go/spf"
	"github.com/emersion/go-msgauth/dkim"
	"github.com/emersion/go-msgauth/dmarc"
	"golang.org/x/net/publicsuffix"
)

// AuthResult is the outcome of the SPF, DKIM and DMARC checks of a received message.
type AuthResult struct {
	SPF, DKIM, DMARC string
	// Policy is the DMARC policy to apply ("none", "quarantine" or "reject").
	Policy string
}

func orgDomain(d string) string {
	d = strings.ToLower(strings.TrimSuffix(d, "."))
	if o, err := publicsuffix.EffectiveTLDPlusOne(d); err == nil {
		return o
	}
	return d
}

func aligned(a, b string, strict bool) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	if strict {
		return a == b
	}
	return orgDomain(a) == orgDomain(b)
}

func domainOf(addr string) string {
	if at := strings.LastIndex(addr, "@"); at >= 0 {
		return strings.ToLower(addr[at+1:])
	}
	return ""
}

// Authenticate runs the SPF, DKIM and DMARC checks of a received message.
func (s *Service) Authenticate(ctx context.Context, ip net.IP, helo, mailFrom, headerFrom string, raw []byte) AuthResult {
	res := AuthResult{SPF: "none", DKIM: "none", DMARC: "none", Policy: "none"}

	// SPF (the HELO identity is used for the empty sender of the bounces)
	spfDomain := domainOf(mailFrom)
	sender := mailFrom
	if sender == "" {
		sender, spfDomain = "postmaster@"+helo, strings.ToLower(helo)
	}
	switch {
	case s.net.CheckSPF != nil:
		res.SPF = s.net.CheckSPF(ctx, ip, helo, sender)
	case ip != nil:
		r, _ := spf.CheckHostWithSender(ip, helo, sender, spf.WithContext(ctx))
		res.SPF = string(r)
	}

	// DKIM
	var dkimDomains []string
	if vs, err := dkim.VerifyWithOptions(bytes.NewReader(raw), &dkim.VerifyOptions{LookupTXT: s.net.LookupTXT, MaxVerifications: 5}); err == nil || len(vs) > 0 {
		for _, v := range vs {
			if v.Err == nil {
				dkimDomains = append(dkimDomains, v.Domain)
			}
		}
		switch {
		case len(dkimDomains) > 0:
			res.DKIM = "pass"
		case len(vs) > 0:
			res.DKIM = "fail"
		}
	}

	// DMARC
	fromDomain := domainOf(headerFrom)
	if fromDomain == "" {
		return res
	}
	rec := s.lookupDMARC(fromDomain)
	if rec == nil {
		return res
	}
	policy := string(rec.Policy)
	if fromDomain != orgDomain(fromDomain) && rec.SubdomainPolicy != "" {
		policy = string(rec.SubdomainPolicy)
	}
	spfOK := res.SPF == "pass" && spfDomain != "" && aligned(spfDomain, fromDomain, rec.SPFAlignment == dmarc.AlignmentStrict)
	dkimOK := false
	for _, d := range dkimDomains {
		if aligned(d, fromDomain, rec.DKIMAlignment == dmarc.AlignmentStrict) {
			dkimOK = true
		}
	}
	if spfOK || dkimOK {
		res.DMARC = "pass"
		return res
	}
	res.DMARC = "fail"
	res.Policy = policy
	return res
}

func (s *Service) lookupDMARC(domain string) *dmarc.Record {
	opts := &dmarc.LookupOptions{LookupTXT: s.net.LookupTXT}
	if rec, err := dmarc.LookupWithOptions(domain, opts); err == nil {
		return rec
	}
	if org := orgDomain(domain); org != domain {
		if rec, err := dmarc.LookupWithOptions(org, opts); err == nil {
			return rec
		}
	}
	return nil
}
