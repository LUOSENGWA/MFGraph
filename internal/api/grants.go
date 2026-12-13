package api

import (
	"net/http"
	"strconv"

	"github.com/LUOSENGWA/MFGraph/internal/ports"
)

const (
	ClaimCapabilities = "MFGraph-Capabilities"
	ClaimQuota        = "MFGraph-Quota-Bytes"
)

// grants decodes only the headers attached by an authenticated proxy.
// It is kept separate from actor parsing for the 0.1.0 upgrade boundary.
func (a *TrustedHeaders) grants(r *http.Request) (ports.Grant, ports.Quota, error) {
	var q ports.Quota
	raw, err := a.single(r, ClaimCapabilities)
	if err != nil {
		return 0, q, err
	}
	g, err := ports.ParseGrant(raw)
	if err != nil {
		return 0, q, a.invalid(ClaimCapabilities, "missing or invalid capability set")
	}
	if len(r.Header.Values(a.prefix+ClaimQuota)) > 0 {
		raw, err = a.single(r, ClaimQuota)
		if err != nil {
			return 0, q, err
		}
		n, err := strconv.ParseUint(raw, 10, 63)
		if err != nil {
			return 0, q, a.invalid(ClaimQuota, "expected a non-negative byte count")
		}
		q = ports.Quota{Bytes: int64(n), Limited: true}
	}
	return g, q, nil
}
