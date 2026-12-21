package service

import (
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"unicode"
)

// The ID/relay endpoint grammar shared by custom-build specs (validateEndpoint)
// and product settings (endpoint): host, host:port, IPv4, IPv4:port, IPv6,
// [IPv6]:port, or unbracketed IPv6:port, with an optional port in 1-65535.
//
// A valid IPv6 literal is one address: the native client brackets it whole,
// so fd00::1:8080 names the address fd00::1:8080, not fd00::1 port 8080. A
// non-literal multi-colon value has no other reading than host:port; the
// native dialer resolves it by splitting at the last colon, so fd00::1:21116
// is [fd00::1]:21116. [addr]:port is the canonical spelling and the only one
// the browser/WebSocket consumers parse; the unbracketed IPv6:port form is
// accepted for native-client compatibility.
//
// IPv6 zones are rejected in every form: the native client only brackets bare
// IPv6, its resolver rejects a bracketed zone, and %25 is URL encoding the
// native config path never decodes. The sole getaddrinfo-resolvable form,
// unbracketed fe80::1%eth0:21116, is not a well-defined host:port value (the
// client's split_host_port cannot parse it) and was never accepted here.
//
// [IPv4]:port is accepted for historical compatibility: the bracketed host is
// a valid IP literal, though the native resolver cannot use a bracketed IPv4
// address.
var (
	errEndpointInvalid = errors.New("invalid endpoint")
	errEndpointPort    = errors.New("invalid endpoint port")
)

// validateEndpointAddress applies the shared grammar. It returns
// errEndpointInvalid or errEndpointPort for its own rules and validateHost's
// error for an invalid host name.
func validateEndpointAddress(value string) error {
	if value == "" || strings.TrimSpace(value) != value || strings.IndexFunc(value, unicode.IsSpace) >= 0 || strings.Contains(value, "\\") {
		return errEndpointInvalid
	}
	if addr, err := netip.ParseAddr(value); err == nil {
		if addr.Zone() != "" {
			return errEndpointInvalid
		}
		return nil // bare IPv4 or IPv6
	}
	if strings.HasPrefix(value, "[") {
		host, port, err := net.SplitHostPort(value)
		if err != nil {
			return errEndpointInvalid
		}
		if err := validateEndpointPort(port); err != nil {
			return err
		}
		addr, err := netip.ParseAddr(host)
		if err != nil || addr.Zone() != "" {
			return errEndpointInvalid
		}
		return nil
	}
	if strings.Contains(value, ":") {
		host, port, err := net.SplitHostPort(value)
		if err != nil || host == "" {
			// Not host:port. The native dialer splits an unbracketed value at
			// the last colon, so a multi-colon value whose prefix is an IPv6
			// address is IPv6:port (fd00::1:21116 is [fd00::1]:21116).
			if i := strings.LastIndexByte(value, ':'); i >= 0 {
				if addr, addrErr := netip.ParseAddr(value[:i]); addrErr == nil && addr.Is6() && addr.Zone() == "" {
					return validateEndpointPort(value[i+1:])
				}
			}
			return errEndpointInvalid
		}
		if err := validateEndpointPort(port); err != nil {
			return err
		}
		if addr, err := netip.ParseAddr(host); err == nil {
			if addr.Zone() != "" {
				return errEndpointInvalid
			}
			return nil
		}
		return validateHost(host)
	}
	return validateHost(value)
}

func validateEndpointPort(port string) error {
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 {
		return errEndpointPort
	}
	return nil
}
