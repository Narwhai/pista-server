package httpsecurity

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
)

func testConfig() Config {
	return Config{
		PublicBaseURL:  "https://music.example.test/",
		Transport:      "trusted-proxy",
		TrustedProxies: []string{"127.0.0.1", "::1"},
	}
}

func testPolicy(t *testing.T) *Policy {
	t.Helper()
	policy, err := New(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func testRequest() *http.Request {
	request := httptest.NewRequest(http.MethodGet, "https://music.example.test/api/server-info", nil)
	request.RemoteAddr = "127.0.0.1:12345"
	request.Header.Set("X-Forwarded-Proto", "https")
	request.Header.Set("X-Forwarded-For", "198.51.100.9")
	return request
}

func TestExplicitDeploymentRequired(t *testing.T) {
	for _, transport := range []string{"", "http", "https", "direct-tls", "trusted-proxy ", "TRUSTED-PROXY"} {
		config := testConfig()
		config.Transport = transport
		if _, err := New(config); err == nil {
			t.Fatalf("accepted transport %q", transport)
		}
	}
	for _, proxies := range [][]string{nil, {}, {""}, {"localhost"}, {"127.0.0.1:8080"}, {"127.0.0.0/8"}, {"0.0.0.0"}, {"::"}, {"192.168.1.1"}, {"2001:db8::1"}, {"::1%lo"}, {" 127.0.0.1"}, {"127.0.0.1", ""}, {"127.0.0.1,::1"}} {
		config := testConfig()
		config.TrustedProxies = proxies
		if _, err := New(config); err == nil {
			t.Fatalf("accepted proxies %q", proxies)
		}
	}
	if _, err := New(Config{}); err == nil {
		t.Fatal("accepted missing deployment configuration")
	}
}

func TestRejectMalformedAndAmbiguousPublicURLs(t *testing.T) {
	for _, value := range []string{
		"https://music.example.test:443/music/", "https://127.0.0.1:443/", "https://[::1]:443/",
		"https://[::ffff:192.0.2.1]/", "https://[::ffff:c000:201]/",
		"", "music.example.test/", "http://music.example.test/", "HTTPS://music.example.test/",
		"https:music.example.test/", "https:///", "https://music.example.test", "https://music.example.test/music",
		"https://user:password@music.example.test/", "https://@music.example.test/",
		"https://music.example.test/?", "https://music.example.test/?secret=redacted", "https://music.example.test/#", "https://music.example.test/#fragment",
		"https://music.example.test//", "https://music.example.test/music//nested/", "https://music.example.test/./", "https://music.example.test/music/../",
		"https://music.example.test/music\\nested/", "https://music.example.test/music%2fnested/", "https://music.example.test/%2e/", "https://music.example.test/%252e/", "https://music.example.test/%6dusic/",
		"https://music.example.test/music;parameter/", "https://music.example.test/music:name/", "https://music.example.test/music name/", "https://music.example.test/músic/",
		"https://MUSIC.example.test/", "https://music.example.test./", "https://music..example.test/", "https://-music.test/", "https://music-.test/", "https://music_test/",
		"https://music.example.test:/", "https://music.example.test:0/", "https://music.example.test:0443/", "https://music.example.test:65536/", "https://music.example.test:+443/",
		"https://127.000.0.1/", "https://127.1/", "https://2130706433/", "https://[music.example.test]/", "https://[127.0.0.1]/", "https://[::1%25lo]/", "https://[0:0:0:0:0:0:0:1]/",
		"https://0x7f000001/", "https://0x7f.0.0.1/", "https://music.123/", "https://music.0xc0ffee/",
		"https://music.example.test/\n", "https://music.example.test/\t",
	} {
		t.Run(value, func(t *testing.T) {
			config := testConfig()
			config.PublicBaseURL = value
			if _, err := New(config); err == nil {
				t.Fatal("accepted malformed or ambiguous public base URL")
			}
		})
	}
}

func TestCanonicalURLsAndPrefixes(t *testing.T) {
	for _, entry := range []struct {
		base, origin, prefix string
	}{
		{"https://music.example.test/", "https://music.example.test", ""},
		{"https://music.example.test/music/", "https://music.example.test", "/music"},
		{"https://music.example.test:8443/music/v1.2-test_~/", "https://music.example.test:8443", "/music/v1.2-test_~"},
		{"https://127.0.0.1/", "https://127.0.0.1", ""},
		{"https://[::1]/music/", "https://[::1]", "/music"},
		{"https://[2001:db8::1]:8443/music/", "https://[2001:db8::1]:8443", "/music"},
	} {
		t.Run(entry.base, func(t *testing.T) {
			config := testConfig()
			config.PublicBaseURL = entry.base
			policy, err := New(config)
			if err != nil {
				t.Fatal(err)
			}
			if policy.Prefix() != entry.prefix || policy.Origin() != entry.origin || policy.CookiePath() != entry.prefix+"/api/auth/refresh" {
				t.Fatalf("unexpected policy: prefix=%q origin=%q cookie=%q", policy.Prefix(), policy.Origin(), policy.CookiePath())
			}
			request := httptest.NewRequest(http.MethodGet, entry.origin+entry.prefix+"/api/server-info", nil)
			request.RemoteAddr = "[::1]:12345"
			request.Header.Set("X-Forwarded-Proto", "https")
			request.Header.Set("X-Forwarded-For", "2001:db8::1234")
			request.Header.Set("Origin", entry.origin)
			request.Header.Set("Sec-Fetch-Site", "same-origin")
			address, err := policy.CheckRequest(request)
			if err != nil || address != netip.MustParseAddr("2001:db8::1234") {
				t.Fatalf("prefixed same-origin request rejected: %v, %v", address, err)
			}
		})
	}
}

type syntheticAddr struct{ network, address string }

func (a syntheticAddr) Network() string { return a.network }
func (a syntheticAddr) String() string  { return a.address }

func TestListenerMustBeLiteralLoopbackTCP(t *testing.T) {
	policy := testPolicy(t)
	for _, address := range []net.Addr{
		nil,
		syntheticAddr{"unix", "/tmp/music.sock"},
		syntheticAddr{"udp", "127.0.0.1:8080"},
		syntheticAddr{"tcp", "localhost:8080"},
		syntheticAddr{"tcp", ":8080"},
		syntheticAddr{"tcp", "0.0.0.0:8080"},
		syntheticAddr{"tcp", "[::]:8080"},
		syntheticAddr{"tcp", "192.168.1.2:8080"},
		syntheticAddr{"tcp", "[2001:db8::1]:8080"},
		syntheticAddr{"tcp", "[::1%lo]:8080"},
		syntheticAddr{"tcp", "127.0.0.1"},
		syntheticAddr{"tcp", "127.0.0.1:0"},
	} {
		if err := policy.ValidateListener(address); err == nil {
			t.Fatalf("accepted unsafe listener %v", address)
		}
	}
	for _, value := range []string{"127.0.0.1:8080", "127.0.0.2:8080", "[::1]:8080"} {
		if err := policy.ValidateListener(syntheticAddr{"tcp", value}); err != nil {
			t.Fatalf("rejected safe listener: %v", err)
		}
	}
	for _, value := range []string{"127.0.0.1:0", "[::1]:0"} {
		listener, err := net.Listen("tcp", value)
		if err != nil {
			t.Fatal(err)
		}
		err = policy.ValidateListener(listener.Addr())
		closeErr := listener.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("real loopback listener rejected: %v, close: %v", err, closeErr)
		}
	}
}

func TestRejectPeerHostHeaderAndOriginSpoofing(t *testing.T) {
	policy := testPolicy(t)
	for _, peer := range []string{"", "localhost:12345", "127.0.0.2:12345", "192.0.2.1:12345", "[2001:db8::1]:12345", "[::1%lo]:12345", "127.0.0.1"} {
		request := testRequest()
		request.RemoteAddr = peer
		if _, err := policy.CheckRequest(request); err == nil {
			t.Fatalf("accepted untrusted peer %q", peer)
		}
	}
	for _, host := range []string{"", "evil.test", "music.example.test.evil.test", "MUSIC.example.test", "music.example.test:443", "music.example.test.", "music.example.test,evil.test"} {
		request := testRequest()
		request.Host = host
		if _, err := policy.CheckRequest(request); err == nil {
			t.Fatalf("accepted incorrect public Host %q", host)
		}
	}
	for _, entry := range []struct {
		name   string
		values []string
	}{
		{"X-Forwarded-Proto", nil}, {"X-Forwarded-Proto", []string{""}}, {"X-Forwarded-Proto", []string{"http"}}, {"X-Forwarded-Proto", []string{"HTTPS"}},
		{"X-Forwarded-Proto", []string{"https,http"}}, {"X-Forwarded-Proto", []string{"https", "https"}}, {"X-Forwarded-Proto", []string{" https"}},
		{"X-Forwarded-For", nil}, {"X-Forwarded-For", []string{""}}, {"X-Forwarded-For", []string{"198.51.100.1,127.0.0.1"}}, {"X-Forwarded-For", []string{"198.51.100.1", "198.51.100.2"}},
		{"X-Forwarded-For", []string{"198.51.100.1:12345"}}, {"X-Forwarded-For", []string{"[2001:db8::1]"}}, {"X-Forwarded-For", []string{"::1%lo"}}, {"X-Forwarded-For", []string{" 198.51.100.1"}}, {"X-Forwarded-For", []string{"unknown"}},
		{"Forwarded", []string{"for=198.51.100.1;proto=https"}}, {"Forwarded", []string{""}}, {"Forwarded", nil},
		{"X-Forwarded-Host", []string{"music.example.test"}}, {"X-Forwarded-Prefix", []string{"/music"}},
		{"Origin", []string{""}}, {"Origin", []string{"null"}}, {"Origin", []string{"https://evil.test"}}, {"Origin", []string{"https://music.example.test/"}},
		{"Origin", []string{"https://music.example.test:443"}}, {"Origin", []string{"https://music.example.test", "https://music.example.test"}}, {"Origin", nil},
		{"Sec-Fetch-Site", []string{"cross-site"}}, {"Sec-Fetch-Site", []string{"same-site"}}, {"Sec-Fetch-Site", []string{"none"}}, {"Sec-Fetch-Site", []string{""}},
		{"Sec-Fetch-Site", []string{"same-origin", "same-origin"}}, {"Sec-Fetch-Site", nil},
	} {
		t.Run(entry.name+strings.Join(entry.values, "|"), func(t *testing.T) {
			request := testRequest()
			request.Header[entry.name] = entry.values
			if _, err := policy.CheckRequest(request); err == nil {
				t.Fatal("accepted missing, ambiguous, or spoofed header")
			}
		})
	}
	for _, name := range []string{"X-Forwarded-Proto", "X-Forwarded-For", "Origin", "Sec-Fetch-Site"} {
		request := testRequest()
		request.Header.Set("Origin", policy.Origin())
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		request.Header[strings.ToLower(name)] = request.Header.Values(name)
		if _, err := policy.CheckRequest(request); err == nil {
			t.Fatalf("accepted case-variant duplicate header %s", name)
		}
	}
}

func TestBothIPFamiliesAndImmutableProxySet(t *testing.T) {
	config := testConfig()
	policy, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	config.TrustedProxies[0] = "192.0.2.1"
	var workers sync.WaitGroup
	for _, peer := range []string{"127.0.0.1:12345", "[::1]:12345"} {
		for _, source := range []string{"198.51.100.9", "2001:db8::9", "::ffff:198.51.100.9"} {
			workers.Go(func() {
				request := testRequest()
				request.RemoteAddr = peer
				request.Header.Set("X-Forwarded-For", source)
				address, err := policy.CheckRequest(request)
				if err != nil || address != netip.MustParseAddr(source).Unmap() {
					t.Errorf("client IP = %v, err = %v", address, err)
				}
			})
		}
	}
	workers.Wait()
	request := testRequest()
	request.RemoteAddr = "192.0.2.1:12345"
	if _, err := policy.CheckRequest(request); err == nil {
		t.Fatal("caller mutated policy proxy set")
	}
}

func TestRejectionErrorsContainNoRequestInformation(t *testing.T) {
	policy := testPolicy(t)
	request := testRequest()
	request.Host = "secret-request-value"
	request.Header.Set("Authorization", "Bearer secret-request-value")
	request.Header.Set("Cookie", "secret-request-value")
	_, err := policy.CheckRequest(request)
	if err == nil || strings.Contains(err.Error(), "secret-request-value") {
		t.Fatalf("request leaked into error: %v", err)
	}
	if _, err := policy.CheckRequest(nil); err == nil {
		t.Fatal("accepted nil request")
	}
	var absent *Policy
	if _, err := absent.CheckRequest(testRequest()); err == nil {
		t.Fatal("accepted nil policy")
	}
	if _, err := new(Policy).CheckRequest(testRequest()); err == nil {
		t.Fatal("accepted uninitialized policy")
	}
}
