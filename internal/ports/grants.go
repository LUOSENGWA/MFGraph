package ports

import (
	"fmt"
	"strings"
)

// Grant is a bit set. A role is resolved by the issuer, never by the module.
type Grant uint8

const (
	Read Grant = 1 << iota
	Write
	Admin
)

func ParseGrant(s string) (Grant, error) {
	var g Grant
	for v := range strings.SplitSeq(s, ",") {
		var flag Grant
		switch strings.Trim(v, " \t") {
		case "read":
			flag = Read
		case "write":
			flag = Write
		case "admin":
			flag = Admin
		default:
			return 0, ErrUnauthenticated
		}
		if g&flag != 0 {
			return 0, ErrUnauthenticated
		}
		g |= flag
	}
	return g, nil
}

// Check is called after resolving the resource. Authentication failures
// precede all resource checks, and hidden resources stay hidden.
func (g Grant) Check(visible bool, need Grant) error {
	if g == 0 || g & ^(Read|Write|Admin) != 0 {
		return ErrUnauthenticated
	}
	if !visible {
		return ErrNotFound
	}
	if need == 0 || g&need != need {
		return ErrCapabilityDenied
	}
	return nil
}

var ErrCapabilityDenied = fmt.Errorf("capability denied: %w", ErrForbidden)

// Quota distinguishes an absent limit from a zero-byte limit.
type Quota struct {
	Bytes   int64
	Limited bool
}
