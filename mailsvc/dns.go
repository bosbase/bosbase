package mailsvc

import (
	"context"
	"net"
	"strings"
	"time"
)

// DNSRecord is a DNS record to create for a mail domain.
type DNSRecord struct {
	Type     string `json:"type"`
	Name     string `json:"name"`
	Value    string `json:"value"`
	Priority int    `json:"priority,omitempty"`
	Purpose  string `json:"purpose"`
	// Status is only set by CheckDNS: "ok", "missing" or "mismatch".
	Status string `json:"status,omitempty"`
}

// DNSRecords lists the DNS records required to receive and send mail for a domain. serverIP may be empty.
func (s *Service) DNSRecords(d *Domain, serverIP string) []DNSRecord {
	host := s.hostname
	recs := []DNSRecord{
		{Type: "MX", Name: d.Domain, Value: host, Priority: 10, Purpose: "Routes the incoming mail of the domain to this server."},
	}
	if serverIP != "" {
		t := "A"
		if strings.Contains(serverIP, ":") {
			t = "AAAA"
		}
		recs = append(recs, DNSRecord{Type: t, Name: host, Value: serverIP, Purpose: "Address of the mail host (must not be proxied by a CDN such as an orange-cloud Cloudflare record)."})
	}
	recs = append(recs,
		DNSRecord{Type: "TXT", Name: d.Domain, Value: "v=spf1 mx ~all", Purpose: "SPF: authorizes this server to send mail for the domain."},
		DNSRecord{Type: "TXT", Name: d.Selector + "._domainkey." + d.Domain, Value: DKIMRecord(d), Purpose: "DKIM: public key that receivers use to verify the signature of the outgoing mail."},
		DNSRecord{Type: "TXT", Name: "_dmarc." + d.Domain, Value: "v=DMARC1; p=none; rua=mailto:postmaster@" + d.Domain, Purpose: "DMARC: policy for the mail that fails SPF and DKIM (start with p=none, tighten later)."},
		DNSRecord{Type: "PTR", Name: serverIP, Value: host, Purpose: "Reverse DNS of the server IP: set it at the hosting provider. Many receivers reject mail without it."},
	)
	return recs
}

// CheckDNS compares the published DNS records of a domain with the expected ones.
func (s *Service) CheckDNS(ctx context.Context, d *Domain, serverIP string) []DNSRecord {
	recs := s.DNSRecords(d, serverIP)
	for i := range recs {
		r := &recs[i]
		switch r.Type {
		case "MX":
			hosts, err := s.net.LookupMX(ctx, d.Domain)
			r.Status = "missing"
			if err == nil {
				for _, h := range hosts {
					if strings.EqualFold(strings.TrimSuffix(h, "."), strings.TrimSuffix(r.Value, ".")) {
						r.Status = "ok"
					} else if r.Status != "ok" {
						r.Status = "mismatch"
					}
				}
			}
		case "TXT":
			vals, err := s.net.LookupTXT(r.Name)
			r.Status = "missing"
			if err != nil || len(vals) == 0 {
				continue
			}
			r.Status = "mismatch"
			prefix := strings.SplitN(r.Value, ";", 2)[0]
			prefix = strings.SplitN(prefix, " ", 2)[0]
			for _, v := range vals {
				if strings.HasPrefix(v, prefix) && (prefix != "v=DKIM1" || strings.Contains(v, "p="+d.DKIMPublic)) {
					r.Status = "ok"
				}
			}
		case "A", "AAAA":
			ctx2, cancel := context.WithTimeout(ctx, 5*time.Second)
			ips, err := net.DefaultResolver.LookupHost(ctx2, r.Name)
			cancel()
			r.Status = "missing"
			if err == nil {
				r.Status = "mismatch"
				for _, ip := range ips {
					if ip == r.Value {
						r.Status = "ok"
					}
				}
			}
		case "PTR":
			if r.Name == "" {
				continue
			}
			names, err := net.LookupAddr(r.Name)
			r.Status = "missing"
			if err == nil && len(names) > 0 {
				r.Status = "mismatch"
				for _, n := range names {
					if strings.EqualFold(strings.TrimSuffix(n, "."), r.Value) {
						r.Status = "ok"
					}
				}
			}
		}
	}
	return recs
}
