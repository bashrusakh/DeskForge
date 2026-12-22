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
// [IPv6]:port, or unbracketed IPv6:port; optional port 1-65535.
//
// A valid IPv6 literal is one address: the native client brackets it whole.
// Non-IPv6 values in its loose literal shape are rejected for the same reason;
// other unbracketed multi-colon values split at the last colon into IPv6:port.
// [addr]:port is canonical for browser/WebSocket consumers.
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
	if matchesNativeIPv6Literal(value) {
		return errEndpointInvalid
	}
	if strings.Contains(value, ":") {
		host, port, err := net.SplitHostPort(value)
		if err != nil || host == "" {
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

func matchesNativeIPv6Literal(value string) bool {
	groups := strings.Split(value, ":")
	if len(groups) < 2 {
		return false
	}
	for i, group := range groups {
		if group == "" {
			if i == 0 || i == len(groups)-1 || groups[i-1] == "" {
				return false
			}
			continue
		}
		if len(group) > 4 {
			return false
		}
		for j := 0; j < len(group); j++ {
			c := group[j]
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
				return false
			}
		}
	}
	return true
}
