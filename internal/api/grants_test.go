package api

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

func TestModuleGrantContract(t *testing.T) {
	a := TrustedHeaders{prefix: "X-Test-"}
	for _, raw := range []string{"", " ", ",read", "read,", "admin,admin", "write,delete", "Read", "read,,write", "*"} {
		r := httptest.NewRequest("GET", "/", nil)
		if raw != "" {
			r.Header.Set(a.prefix+ClaimCapabilities, raw)
		}
		if _, _, err := a.grants(r); !errors.Is(err, ports.ErrUnauthenticated) {
			t.Fatalf("accepted %q: %v", raw, err)
		}
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Add(a.prefix+ClaimCapabilities, "read, write")
	g, q, err := a.grants(r)
	if err != nil || q.Limited || g != ports.Read|ports.Write {
		t.Fatal(g, q, err)
	}
	if err := g.Check(false, ports.Admin); !errors.Is(err, ports.ErrNotFound) {
		t.Fatal("cross-project", err)
	}
	if err := g.Check(true, ports.Admin); !errors.Is(err, ports.ErrCapabilityDenied) {
		t.Fatal("takeover", err)
	}
	if err := g.Check(true, ports.Write); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(ports.Read.Check(true, ports.Write), ports.ErrCapabilityDenied) {
		t.Fatal("reader can write")
	}
	r.Header.Add(a.prefix+ClaimCapabilities, "admin")
	if _, _, err = a.grants(r); !errors.Is(err, ports.ErrUnauthenticated) {
		t.Fatal("duplicated grant", err)
	}
	r.Header.Set(a.prefix+ClaimCapabilities, "read,write,admin")
	for _, v := range []string{"", "-1", "+1", "1.5", "no-limit", "9223372036854775808"} {
		r.Header.Set(a.prefix+ClaimQuota, v)
		if _, _, err = a.grants(r); !errors.Is(err, ports.ErrUnauthenticated) {
			t.Fatalf("invalid quota %q became unlimited", v)
		}
	}
	r.Header.Set(a.prefix+ClaimQuota, "0")
	g, q, err = a.grants(r)
	if err != nil || !q.Limited || q.Bytes != 0 || g.Check(true, ports.Admin) != nil {
		t.Fatal(g, q, err)
	}
	r.Header.Add(a.prefix+ClaimQuota, "10")
	if _, _, err = a.grants(r); !errors.Is(err, ports.ErrUnauthenticated) {
		t.Fatal("duplicated quota", err)
	}
}
