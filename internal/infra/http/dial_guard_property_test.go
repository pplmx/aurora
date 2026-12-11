package http

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// dialPolicyFamily is one concrete address family with its expected policy
// answer known from the documented rules rather than from the code under test.
type dialPolicyFamily struct {
	// host returns an address literal of the family.
	host func(t *rapid.T) string
	// blocked is the policy answer the dial guard must give.
	blocked bool
	// ipv6 marks hosts that must be bracketed in host:port form.
	ipv6 bool
}

// dialPolicyFamilyGen samples an IPv4/IPv6 literal whose classification the
// netguard policy fixes: loopback, RFC1918, link-local, CGNAT, multicast,
// reserved, documentation, IPv4-mapped and IPv6 translation/ULA ranges are
// blocked; ordinary public ranges are not. Keeping the expected answer beside
// the generator means the property does not merely ask the implementation to
// grade itself.
func dialPolicyFamilyGen() *rapid.Generator[dialPolicyFamily] {
	return rapid.SampledFrom([]dialPolicyFamily{
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("127.%d.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"), rapid.IntRange(0, 255).Draw(t, "c"))
		}, blocked: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("10.%d.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"), rapid.IntRange(0, 255).Draw(t, "c"))
		}, blocked: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("172.%d.%d.%d", rapid.IntRange(16, 31).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"), rapid.IntRange(0, 255).Draw(t, "c"))
		}, blocked: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("192.168.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"))
		}, blocked: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("169.254.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"))
		}, blocked: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("100.%d.%d.%d", rapid.IntRange(64, 127).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"), rapid.IntRange(0, 255).Draw(t, "c"))
		}, blocked: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("0.%d.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"), rapid.IntRange(0, 255).Draw(t, "c"))
		}, blocked: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("224.%d.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"), rapid.IntRange(0, 255).Draw(t, "c"))
		}, blocked: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("240.%d.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"), rapid.IntRange(0, 255).Draw(t, "c"))
		}, blocked: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("::ffff:10.%d.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"), rapid.IntRange(0, 255).Draw(t, "c"))
		}, blocked: true, ipv6: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("::ffff:127.0.0.%d", rapid.IntRange(1, 254).Draw(t, "a"))
		}, blocked: true, ipv6: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("fc%02x:%x::%x", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 0xffff).Draw(t, "b"), rapid.IntRange(1, 0xffff).Draw(t, "c"))
		}, blocked: true, ipv6: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("fe80::%x", rapid.IntRange(1, 0xffff).Draw(t, "a"))
		}, blocked: true, ipv6: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("64:ff9b::%x:%x", rapid.IntRange(1, 0xffff).Draw(t, "a"),
				rapid.IntRange(1, 0xffff).Draw(t, "b"))
		}, blocked: true, ipv6: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("2002:%x:%x::1", rapid.IntRange(1, 0xffff).Draw(t, "a"),
				rapid.IntRange(1, 0xffff).Draw(t, "b"))
		}, blocked: true, ipv6: true},
		{host: func(t *rapid.T) string {
			return "2001:db8::" + fmt.Sprint(rapid.IntRange(1, 0xffff).Draw(t, "a"))
		}, blocked: true, ipv6: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("8.8.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(1, 254).Draw(t, "b"))
		}, blocked: false},
		{host: func(t *rapid.T) string {
			first := rapid.SampledFrom([]int{1, 12, 13, 23, 50, 80, 90, 101, 110, 126}).Draw(t, "a")
			return fmt.Sprintf("%d.%d.%d.%d", first,
				rapid.IntRange(0, 255).Draw(t, "b"), rapid.IntRange(0, 255).Draw(t, "c"),
				rapid.IntRange(1, 254).Draw(t, "d"))
		}, blocked: false},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("2606:4700:%x::%x", rapid.IntRange(1, 0xffff).Draw(t, "a"),
				rapid.IntRange(1, 0xffff).Draw(t, "b"))
		}, blocked: false, ipv6: true},
		{host: func(t *rapid.T) string {
			return fmt.Sprintf("::ffff:8.8.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(1, 254).Draw(t, "b"))
		}, blocked: false, ipv6: true},
	})
}

// dialGuardCase is one generated address and the policy answer the dial guard
// must give for it. The answer is fixed by the family that produced the
// literal (or by the malformed shape), never by asking the implementation
// under test.
type dialGuardCase struct {
	addr    string
	refused bool
}

// dialGuardAddressGen builds a host:port string together with its expected
// policy answer. Malformed addresses are included: the dial path must refuse
// anything it cannot classify (fail closed) rather than treat it as a name.
func dialGuardAddressGen() *rapid.Generator[dialGuardCase] {
	return rapid.Custom(func(t *rapid.T) dialGuardCase {
		if rapid.IntRange(0, 9).Draw(t, "malformed") == 0 {
			return dialGuardCase{
				addr: rapid.SampledFrom([]string{
					"10.0.0.1",          // missing port
					"::1:443",           // unbracketed IPv6 cannot split
					"[::1",              // unbalanced bracket
					"not-an-ip:443",     // unresolved name is refused at dial time
					"example.com:443",   // ditto
					"256.1.1.1:443",     // not an IP literal
					"[127.0.0.1]:https", // non-numeric port does not change the host
					"fe80::1%eth0:443",  // zone without brackets cannot split
					"",                  // empty address
					"localhost:443",     // name, never resolved by the policy
				}).Draw(t, "malformedAddr"),
				refused: true,
			}
		}
		family := dialPolicyFamilyGen().Draw(t, "family")
		host := family.host(t)
		port := fmt.Sprint(rapid.IntRange(1, 65535).Draw(t, "port"))
		addr := net.JoinHostPort(host, port)
		if family.ipv6 {
			addr = "[" + host + "]:" + port
		}
		return dialGuardCase{addr: addr, refused: family.blocked}
	})
}

// TestDialGuardBlocksEveryBlockedLiteral covers B034: SSRF was
// checked only when a source was saved, so the address actually dialed was
// never re-checked — a DNS answer or a rebinding between validation and dial
// could reach loopback, RFC1918, link-local/cloud-metadata or IPv6 translation
// space. The property generates blocked and public literals across IPv4,
// IPv6, IPv4-mapped and NAT64/6to4 spellings plus malformed addresses; it
// asserts the guard installed in the production transport refuses exactly the
// non-public destinations, independent of port and spelling, and never lets an
// unparseable address through.
func TestDialGuardBlocksEveryBlockedLiteral(t *testing.T) {
	fetcher, err := NewFetcherWithTimeout(10, time.Minute, time.Second)
	if err != nil {
		t.Fatalf("build fetcher: %v", err)
	}
	security, ok := fetcher.client.Transport.(*securityTransport)
	if !ok {
		t.Fatalf("transport = %T, want *securityTransport", fetcher.client.Transport)
	}
	if security.dialer == nil || security.dialer.ControlContext == nil {
		t.Fatal("fetcher transport has no guarded dialer; every dial would bypass the SSRF policy")
	}
	guard := security.dialer.ControlContext

	rapid.Check(t, func(t *rapid.T) {
		generated := dialGuardAddressGen().Draw(t, "addr")
		addr, wantRefused := generated.addr, generated.refused

		err := guard(context.Background(), "tcp", addr, nil)
		if wantRefused && (err == nil || !errors.Is(err, ErrBlockedDestination)) {
			t.Fatalf("dial guard accepted %q (err %v); a blocked or unparseable destination "+
				"must fail closed", addr, err)
		}
		if !wantRefused && err != nil {
			t.Fatalf("dial guard refused public destination %q: %v", addr, err)
		}

		// The same decision must hold through the free function the
		// transport's control hook calls, so the policy cannot be right in
		// one place and wrong in the other.
		free := checkDialDestination(context.Background(), "tcp", addr, nil)
		if (err == nil) != (free == nil) {
			t.Fatalf("dial guard and checkDialDestination disagree on %q: %v vs %v", addr, err, free)
		}

		// A context carrying the trusted-proxy marker is the one carve-out:
		// the configured proxy endpoint may live in private space. The marker
		// is request-scoped, so the same address without it must stay refused.
		state := &proxyDialState{}
		state.proxied.Store(true)
		proxiedCtx := context.WithValue(context.Background(), proxyDialContextKey{}, state)
		if err := guard(proxiedCtx, "tcp", addr, nil); err != nil {
			t.Fatalf("trusted proxy endpoint %q refused: %v", addr, err)
		}
	})
}
