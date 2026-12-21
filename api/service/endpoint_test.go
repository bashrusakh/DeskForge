package service

import "testing"

// TestIDRelayEndpointValidatorsAgree pins the one ID/relay endpoint grammar
// shared by the custom-build spec validator (validateEndpoint) and product
// settings (endpoint). Both authoritative validators must reach the same
// verdict for every value: host, host:port, IPv4, IPv4:port, IPv6, [IPv6]:port.
func TestIDRelayEndpointValidatorsAgree(t *testing.T) {
	cases := []struct {
		name  string
		value string
		valid bool
	}{
		// Both validators accept these now; product settings previously
		// rejected the IPv4-embedded form ::ffff:1.2.3.4.
		{"host", "id.example.com", true},
		{"host port", "id.example.com:21116", true},
		{"ipv4", "1.2.3.4", true},
		{"ipv4 port", "1.2.3.4:21116", true},
		// Historical IP-literal acceptance: the bracketed host is a valid
		// IPv4 address, though the native resolver cannot use it.
		{"bracketed ipv4 port", "[1.2.3.4]:21116", true},
		{"ipv6 port", "[2001:db8::1]:21116", true},
		{"ipv6 full port", "[2001:db8:0:0:0:0:0:1]:21116", true},
		{"ipv6 bare", "2001:db8::1", true},
		{"ipv6 full bare", "2001:db8:0:0:0:0:0:1", true},
		{"ipv6 loopback", "::1", true},
		{"ipv6 embedded ipv4", "::ffff:1.2.3.4", true},
		// Not a valid literal, so the native dialer reads it as [addr]:port.
		{"ipv6 unbracketed port", "fd00::1:21116", true},
		{"ipv6 loopback unbracketed port", "::1:21116", true},
		{"ipv6 compressed unbracketed port", "2001:db8::1:21116", true},
		// Five-digit ports and IPv4-embedded prefixes do not match the native
		// loose literal shape, so the native resolver reads IPv6:port.
		{"ipv6 full unbracketed port", "2001:db8:0:0:0:0:0:1:21116", true},
		{"ipv6 embedded ipv4 unbracketed port", "0:0:0:0:0:ffff:1.2.3.4:21116", true},
		// A valid literal stays one address: the final group is not a port.
		{"ipv6 zero group", "fd00::1:0", true},
		{"ipv6 literal port group", "fd00::1:8080", true},
		{"port upper bound", "[2001:db8::1]:65535", true},
		{"port leading zero", "id.example.com:080", true},

		// Empty port: the native client treats any ':' as a port separator,
		// so a stored "host:" is announced as-is and fails to dial.
		{"host empty port", "id.example.com:", false},
		{"ipv4 empty port", "1.2.3.4:", false},
		{"ipv6 empty port", "[2001:db8::1]:", false},
		{"port zero", "id.example.com:0", false},
		{"port too large", "id.example.com:65536", false},
		{"port not numeric", "id.example.com:http", false},

		// A bracketed host is an IP literal that must carry a port.
		{"bracketed ipv6 no port", "[2001:db8::1]", false},
		{"bracketed hostname", "[id.example.com]:21116", false},

		// Zone identifiers are rejected in every spelling; see
		// validateEndpointAddress for the native-client evidence.
		{"zoned ipv6 port", "[fe80::1%eth0]:21116", false},
		{"zoned ipv6 encoded port", "[fe80::1%25eth0]:21116", false},
		{"zoned ipv6", "[fe80::1%eth0]", false},
		{"zoned ipv6 encoded", "[fe80::1%25eth0]", false},
		{"zoned ipv6 bare port", "fe80::1%eth0:21116", false},
		{"zoned ipv6 bare encoded port", "fe80::1%25eth0:21116", false},

		// A non-literal unbracketed IPv6:port still needs a usable port; see
		// validateEndpointAddress.
		{"ipv6 unbracketed port too large", "fd00::1:65536", false},
		{"ipv6 unbracketed port not numeric", "fd00::1:http", false},

		// Values matching the native loose IPv6-literal shape that are not a
		// valid IPv6 address are bracketed whole by the native client and are
		// rejected, including hex-only host:port values.
		{"ipv6 full unbracketed literal shape port", "2001:db8:0:0:0:0:0:1:8080", false},
		{"ipv6 compressed literal shape port", "1:2:3:4:5:6::7:8080", false},
		{"hex host port", "dead:8080", false},

		// A sign is not part of a decimal port.
		{"host signed port", "host:+80", false},

		// Other malformed values both reject.
		{"scheme", "http://id.example.com", false},
		{"path", "id.example.com/path", false},
		{"query", "id.example.com?x", false},
		{"userinfo", "user@id.example.com", false},
		{"missing host", ":21116", false},
		{"double colon port", "id.example.com::21116", false},
		{"backslash", "id.example.com\\21116", false},
		{"space", "id.example.com: 21116", false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			raw := validateEndpoint("endpoint", test.value)
			setting := endpoint(false)(test.value)
			if (raw == nil) != test.valid {
				t.Errorf("validateEndpoint(%q) = %v, want valid=%v", test.value, raw, test.valid)
			}
			if (setting == nil) != test.valid {
				t.Errorf("endpoint(false)(%q) = %v, want valid=%v", test.value, setting, test.valid)
			}
			if (raw == nil) != (setting == nil) {
				t.Errorf("validators disagree for %q: validateEndpoint=%v endpoint=%v", test.value, raw, setting)
			}
		})
	}
}

func TestIDRelayEndpointEmptyValue(t *testing.T) {
	// An empty value means "unset" for the custom-build field and for the
	// optional product setting; the required product setting rejects it.
	if err := validateEndpoint("endpoint", ""); err != nil {
		t.Errorf("validateEndpoint(\"\") = %v, want nil", err)
	}
	if err := endpoint(true)(""); err != nil {
		t.Errorf("endpoint(true)(\"\") = %v, want nil", err)
	}
	if err := endpoint(false)(""); err == nil {
		t.Error("endpoint(false)(\"\") = nil, want required-value error")
	}
}
