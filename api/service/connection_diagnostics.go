package service

import (
	"context"
	"crypto/tls"
	"net"
	"sort"
	"strings"
	"time"
)

type ConnectionDiagnostics struct {
	Domain string `json:"domain"`
	DNSStatus string `json:"dns_status"`
	DNSAddresses []string `json:"dns_addresses"`
	TLSStatus string `json:"tls_status"`
	TLSNotAfter *time.Time `json:"tls_not_after,omitempty"`
}

type lookupDomain func(context.Context, string) ([]string, error)
type probeCertificate func(context.Context, string) (time.Time, error)

// Inspect only the deployment-configured domain and the local HTTPS listener.
// No request-supplied target, no outbound HTTP, and no certificate verification bypass.
func CheckStandaloneConnection(ctx context.Context, domain string) ConnectionDiagnostics {
	return inspectStandaloneConnection(ctx, domain, net.DefaultResolver.LookupHost, localHTTPSCertificate)
}

func inspectStandaloneConnection(ctx context.Context, domain string, lookup lookupDomain, certificate probeCertificate) ConnectionDiagnostics {
	domain = strings.ToLower(strings.TrimSpace(domain))
	result := ConnectionDiagnostics{Domain: domain, DNSStatus: "external", TLSStatus: "external", DNSAddresses: []string{}}
	if domain == "" {
		return result
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	type dnsResult struct { addresses []string; err error }
	type tlsResult struct { expiry time.Time; err error }
	dns := make(chan dnsResult, 1)
	tlsCheck := make(chan tlsResult, 1)
	go func() { addresses, err := lookup(ctx, domain); dns <- dnsResult{addresses, err} }()
	go func() { expiry, err := certificate(ctx, domain); tlsCheck <- tlsResult{expiry, err} }()
	result.DNSStatus, result.TLSStatus = "unavailable", "unavailable"
	for dns != nil || tlsCheck != nil {
		select {
		case got := <-dns:
			dns = nil
			if got.err == nil && len(got.addresses) > 0 {
				sort.Strings(got.addresses)
				result.DNSStatus = "resolved"
				result.DNSAddresses = got.addresses
			}
		case got := <-tlsCheck:
			tlsCheck = nil
			if got.err == nil {
				expiry := got.expiry.UTC()
				result.TLSStatus = "verified"
				result.TLSNotAfter = &expiry
			}
		case <-ctx.Done():
			return result
		}
	}
	return result
}

func localHTTPSCertificate(ctx context.Context, domain string) (time.Time, error) {
	dialer := tls.Dialer{Config: &tls.Config{ServerName: domain, MinVersion: tls.VersionTLS12}}
	conn, err := dialer.DialContext(ctx, "tcp", "127.0.0.1:443")
	if err != nil {
		return time.Time{}, err
	}
	defer conn.Close()
	state := conn.(*tls.Conn).ConnectionState()
	return state.PeerCertificates[0].NotAfter, nil
}
