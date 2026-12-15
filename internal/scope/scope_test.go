package scope

import "testing"

func tg(t *testing.T, u string) Target {
	t.Helper()
	x, err := ParseURL(u)
	if err != nil {
		t.Fatalf("%s: %v", u, err)
	}
	return x
}

func TestRules(t *testing.T) {
	cases := []struct {
		typ, pattern string
		yes, no      []string
	}{
		{TypeHost, "Example.com", []string{"http://example.com/", "https://EXAMPLE.com:8443/x?y=1"}, []string{"https://www.example.com/", "https://example.com.evil.net/"}},
		{TypeHost, "*.example.com", []string{"https://example.com/", "https://a.b.example.com/x"}, []string{"https://notexample.com/"}},
		{TypeHost, "example.com:8443", []string{"https://example.com:8443/"}, []string{"https://example.com/"}},
		{TypeHost, "10.0.0.0/24", []string{"http://10.0.0.7/", "https://10.0.0.255:9/"}, []string{"http://10.0.1.1/", "http://example.com/"}},
		{TypeHost, "192.168.1.5", []string{"http://192.168.1.5:8080/a"}, []string{"http://192.168.1.50/"}},
		{TypeHost, "[::1]:8080", []string{"http://[::1]:8080/"}, []string{"http://[::1]:80/"}},
		{TypePrefix, "https://example.com/api", []string{"https://example.com/api", "https://example.com/api/", "https://example.com/api/users?id=1"}, []string{"https://example.com/apiv2", "http://example.com/api", "https://example.com:8443/api"}},
		{TypePrefix, "https://example.com/api/", []string{"https://example.com/api/x"}, []string{"https://example.com/api"}},
		{TypePrefix, "example.com/admin", []string{"http://example.com/admin/x", "https://example.com:8443/admin"}, []string{"https://example.com/"}},
		{TypePrefix, "https://*.example.com/", []string{"https://cdn.example.com/x"}, []string{"http://cdn.example.com/x"}},
		{TypeExact, "https://example.com/login", []string{"https://example.com/login", "https://example.com/login?next=/"}, []string{"https://example.com/login/", "https://example.com/login2"}},
		{TypeRegex, `^https://[^/]+\.example\.com/.*\.php`, []string{"https://a.example.com/x/index.php?q=1"}, []string{"https://example.com/index.php"}},
	}
	for _, c := range cases {
		r := Rule{Mode: Include, Type: c.typ, Pattern: c.pattern, Enabled: true}
		m, errs := Compile([]Rule{r})
		if len(errs) > 0 {
			t.Fatalf("%s %q: %v", c.typ, c.pattern, errs[0])
		}
		for _, u := range c.yes {
			if !m.Match(tg(t, u)) {
				t.Errorf("%s %q should match %s", c.typ, c.pattern, u)
			}
		}
		for _, u := range c.no {
			if m.Match(tg(t, u)) {
				t.Errorf("%s %q should not match %s", c.typ, c.pattern, u)
			}
		}
	}
}

func TestIncludeExclude(t *testing.T) {
	m, errs := Compile([]Rule{
		{Mode: Include, Type: TypeHost, Pattern: "*.example.com", Enabled: true},
		{Mode: Exclude, Type: TypePrefix, Pattern: "https://example.com/logout", Enabled: true},
		{Mode: Exclude, Type: TypeHost, Pattern: "cdn.example.com", Enabled: false}, // disabled
	})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	in, inc, ex := m.Explain(tg(t, "https://example.com/logout?all=1"))
	if in || inc == nil || ex == nil || ex.Pattern != "https://example.com/logout" {
		t.Fatalf("logout: in=%v inc=%v ex=%v", in, inc, ex)
	}
	if !m.Match(tg(t, "https://cdn.example.com/a.js")) {
		t.Fatal("disabled exclude rule applied")
	}
	if (&Matcher{}).Defined() || !m.Defined() {
		t.Fatal("Defined")
	}
	var nilM *Matcher
	if nilM.Match(tg(t, "https://example.com/")) {
		t.Fatal("nil matcher matched")
	}
}

func TestNormalizeAndErrors(t *testing.T) {
	ok := []struct{ typ, in, out string }{
		{TypeHost, " Example.COM. ", "example.com"},
		{TypeHost, "*.Example.com:443", "*.example.com:443"},
		{TypePrefix, "HTTPS://Example.com:443", "https://example.com/"},
		{TypePrefix, "http://example.com:8080/a", "http://example.com:8080/a"},
		{TypeExact, "example.com/login", "example.com/login"},
	}
	for _, c := range ok {
		r, err := Normalize(Rule{Mode: Include, Type: c.typ, Pattern: c.in})
		if err != nil || r.Pattern != c.out {
			t.Errorf("%s %q -> %q (%v), want %q", c.typ, c.in, r.Pattern, err, c.out)
		}
	}
	bad := []Rule{
		{Mode: Include, Type: TypeHost, Pattern: "https://example.com"},
		{Mode: Include, Type: TypeHost, Pattern: "example.com/api"},
		{Mode: Include, Type: TypeHost, Pattern: "example.com:99999"},
		{Mode: Include, Type: TypeHost, Pattern: ""},
		{Mode: Include, Type: TypePrefix, Pattern: "ftp://example.com/"},
		{Mode: Include, Type: TypePrefix, Pattern: "https://example.com/a?b=1"},
		{Mode: Include, Type: TypeRegex, Pattern: "("},
		{Mode: "maybe", Type: TypeHost, Pattern: "example.com"},
		{Mode: Include, Type: "glob", Pattern: "example.com"},
	}
	for _, r := range bad {
		if _, err := Normalize(r); err == nil {
			t.Errorf("accepted %+v", r)
		}
	}
	_, errs := Compile([]Rule{{Mode: Include, Type: TypeRegex, Pattern: "(", Enabled: true}, {Mode: Include, Type: TypeHost, Pattern: "a.com", Enabled: true}})
	if len(errs) != 1 || errs[0] == nil {
		t.Fatalf("errs %v", errs)
	}
}
