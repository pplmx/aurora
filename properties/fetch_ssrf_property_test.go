package properties

import (
	"errors"
	"fmt"
	"net"
	"testing"

	"pgregory.net/rapid"

	"github.com/pplmx/aurora/internal/app/oracleapp"
	"github.com/pplmx/aurora/internal/domain/oracle"
)

// countingOracleFetcher records whether a fetch was attempted. The SSRF
// property needs to prove the guard short-circuits before the dial, so a fake
// that merely returns data is not enough: the call count is the signal.
type countingOracleFetcher struct {
	calls int
	data  *oracle.OracleData
	err   error
}

func (f *countingOracleFetcher) FetchData(_ *oracle.DataSource) (*oracle.OracleData, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.data, nil
}

// blockedSSRFHostGen builds an IP literal in a destination class the Oracle
// SSRF policy refuses. Every value is textual, so the fetch-time validator
// decides from the literal without a DNS lookup; the generated space covers
// loopback, RFC1918, link-local/cloud-metadata, CGNAT, reserved, multicast,
// IPv6 ULA/link-local, IPv4-mapped IPv6 and the NAT64/6to4 translation forms
// that historically escaped an IPv4-only block list.
func blockedSSRFHostGen() *rapid.Generator[string] {
	return rapid.Custom(func(t *rapid.T) string {
		switch rapid.IntRange(0, 12).Draw(t, "family") {
		case 0:
			return fmt.Sprintf("127.%d.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"), rapid.IntRange(1, 254).Draw(t, "c"))
		case 1:
			return fmt.Sprintf("10.%d.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"), rapid.IntRange(0, 255).Draw(t, "c"))
		case 2:
			return fmt.Sprintf("192.168.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"))
		case 3:
			return fmt.Sprintf("169.254.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"))
		case 4:
			return fmt.Sprintf("172.%d.%d.%d", rapid.IntRange(16, 31).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"), rapid.IntRange(0, 255).Draw(t, "c"))
		case 5:
			return fmt.Sprintf("100.%d.%d.%d", rapid.IntRange(64, 127).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"), rapid.IntRange(0, 255).Draw(t, "c"))
		case 6:
			return fmt.Sprintf("224.%d.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"), rapid.IntRange(0, 255).Draw(t, "c"))
		case 7:
			return "::1"
		case 8:
			return fmt.Sprintf("fc%02x:%x::%x", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 0xffff).Draw(t, "b"), rapid.IntRange(1, 0xffff).Draw(t, "c"))
		case 9:
			return fmt.Sprintf("fe80::%x", rapid.IntRange(1, 0xffff).Draw(t, "a"))
		case 10:
			return fmt.Sprintf("::ffff:10.%d.%d.%d", rapid.IntRange(0, 255).Draw(t, "a"),
				rapid.IntRange(0, 255).Draw(t, "b"), rapid.IntRange(1, 254).Draw(t, "c"))
		case 11:
			return fmt.Sprintf("64:ff9b::%x:%x", rapid.IntRange(0, 0xffff).Draw(t, "a"),
				rapid.IntRange(1, 0xffff).Draw(t, "b"))
		default:
			return fmt.Sprintf("2002:%x:%x::1", rapid.IntRange(0, 0xffff).Draw(t, "a"),
				rapid.IntRange(0, 0xffff).Draw(t, "b"))
		}
	})
}

// publicSSRFHostGen builds public IP literals. The positive control is what
// keeps the property from passing for a guard that refuses everything.
func publicSSRFHostGen() *rapid.Generator[string] {
	return rapid.Custom(func(t *rapid.T) string {
		switch rapid.IntRange(0, 2).Draw(t, "family") {
		case 0:
			return rapid.SampledFrom([]string{"8.8.8.8", "1.1.1.1", "9.9.9.9", "93.184.216.34"}).
				Draw(t, "known")
		case 1:
			first := rapid.SampledFrom([]int{11, 12, 13, 23, 50, 80, 90, 101, 110, 126}).Draw(t, "a")
			return fmt.Sprintf("%d.%d.%d.%d", first, rapid.IntRange(0, 255).Draw(t, "b"),
				rapid.IntRange(0, 255).Draw(t, "c"), rapid.IntRange(1, 254).Draw(t, "d"))
		default:
			return fmt.Sprintf("2606:4700:%x::%x", rapid.IntRange(0, 0xffff).Draw(t, "a"),
				rapid.IntRange(1, 0xffff).Draw(t, "b"))
		}
	})
}

// ssrfURL builds an http(s) URL around host, with an optional userinfo and
// path/query so the guard must look at the host and not at incidental text.
func ssrfURL(t *rapid.T, label, host string) string {
	if net.ParseIP(host) != nil && containsColon(host) {
		host = "[" + host + "]"
	}
	userinfo := ""
	if rapid.IntRange(0, 3).Draw(t, label+"Userinfo") == 0 {
		userinfo = "feed:secret@"
	}
	scheme := rapid.SampledFrom([]string{"http", "https"}).Draw(t, label+"Scheme")
	port := fmt.Sprint(rapid.IntRange(1, 65535).Draw(t, label+"Port"))
	path := rapid.SampledFrom([]string{"/data", "/v1/price?feed=spot", ""}).Draw(t, label+"Path")
	return scheme + "://" + userinfo + host + ":" + port + path
}

func containsColon(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == ':' {
			return true
		}
	}
	return false
}

// TestFetchRevalidatesSourceURLAgainstSSRF covers B025/ISS-059: a source URL
// was validated only when it was added, so a host rebound into private space —
// or a URL edited in the store after the add — was dialed at fetch time. The
// property stores a public source, then (in the rebound style) overwrites its
// URL with a generated blocked literal, exactly the state the fetch command
// can observe; it asserts every blocked destination is refused as an invalid
// source before the fetcher is called, and that a public destination still
// fetches so the guard is not a blanket refusal.
func TestFetchRevalidatesSourceURLAgainstSSRF(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		repo := oracle.NewInmemRepo()
		source := &oracle.DataSource{
			ID:      "generated-source",
			Name:    "Generated feed",
			Type:    "json",
			Enabled: true,
			// Add-time URL is public: this is the state a source was
			// legitimately created in.
			URL: ssrfURL(t, "addURL", publicSSRFHostGen().Draw(t, "addHost")),
		}
		if err := repo.SaveSource(source); err != nil {
			t.Fatalf("save source: %v", err)
		}

		fetcher := &countingOracleFetcher{data: &oracle.OracleData{
			ID: "generated-data", SourceID: source.ID, Value: "42", Timestamp: 1,
		}}
		uc := oracleapp.NewFetchDataUseCaseWithDeps(repo, fetcher)

		hostile := rapid.Bool().Draw(t, "rebound")
		wantRefused := hostile
		if hostile {
			// The store now says the source points at a blocked destination.
			// The fetch must re-apply the policy instead of trusting the
			// add-time result.
			source.URL = ssrfURL(t, "fetchURL", blockedSSRFHostGen().Draw(t, "fetchHost"))
			if err := repo.SaveSource(source); err != nil {
				t.Fatalf("update source URL: %v", err)
			}
		} else {
			source.URL = ssrfURL(t, "publicURL", publicSSRFHostGen().Draw(t, "publicHost"))
			if err := repo.SaveSource(source); err != nil {
				t.Fatalf("update source URL: %v", err)
			}
		}

		_, err := uc.Execute(&oracleapp.FetchDataRequest{SourceID: source.ID})
		if wantRefused {
			if err == nil {
				t.Fatalf("fetch from blocked source URL %q succeeded; the request would "+
					"have been dialed into internal space", source.URL)
			}
			if !errors.Is(err, oracle.ErrInvalidSource) {
				t.Fatalf("blocked source URL error = %v, want ErrInvalidSource so the "+
					"caller answers 400 INVALID_SOURCE rather than 500", err)
			}
			if fetcher.calls != 0 {
				t.Fatalf("fetcher was called %d time(s) for blocked source URL %q; the "+
					"guard must short-circuit before the dial", fetcher.calls, source.URL)
			}
			saved, savedErr := repo.GetDataBySource(source.ID, 0)
			if savedErr != nil {
				t.Fatalf("read saved data: %v", savedErr)
			}
			if len(saved) != 0 {
				t.Fatalf("blocked fetch persisted %d data row(s)", len(saved))
			}
			return
		}

		if err != nil {
			t.Fatalf("fetch from public source URL %q failed: %v; the SSRF guard must "+
				"not refuse public feeds", source.URL, err)
		}
		if fetcher.calls != 1 {
			t.Fatalf("public source URL %q fetched %d time(s), want exactly 1", source.URL, fetcher.calls)
		}
		saved, err := repo.GetDataBySource(source.ID, 0)
		if err != nil {
			t.Fatalf("read saved data: %v", err)
		}
		if len(saved) != 1 || saved[0].Value != "42" {
			t.Fatalf("saved readings = %+v, want the fetcher's one reading", saved)
		}
	})
}
