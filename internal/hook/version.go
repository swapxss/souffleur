package hook

import (
	"strconv"
	"strings"
)

// compareBuilds orders two builds ("0.1.0+3c91ecc") by the semantic version before the
// '+'; the commit after it carries no order, so two builds of one version compare equal and
// the hook replaces neither with the other (upgrade). A build whose version does not parse (a
// development build reads "dev") sorts below every one that does, so the hook can never
// take one for newer than a release and refuse to touch it, and a release always replaces
// it. Two unparsable versions compare equal.
func compareBuilds(a, b string) int {
	va, okA := parseVersion(a)
	vb, okB := parseVersion(b)
	switch {
	case !okA && !okB:
		return 0
	case !okA:
		return -1
	case !okB:
		return 1
	}
	for i := range va.core {
		if va.core[i] != vb.core[i] {
			if va.core[i] < vb.core[i] {
				return -1
			}
			return 1
		}
	}
	return comparePre(va.pre, vb.pre)
}

type version struct {
	core [3]uint64
	pre  []string // pre-release identifiers, nil for a release
}

// parseVersion reads MAJOR.MINOR.PATCH with an optional -pre-release, after dropping a
// leading "v" and everything from the '+'.
func parseVersion(build string) (version, bool) {
	var v version
	s, _, _ := strings.Cut(build, "+")
	s = strings.TrimPrefix(s, "v")
	s, pre, hasPre := strings.Cut(s, "-")
	parts := strings.Split(s, ".")
	if len(parts) != len(v.core) {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return v, false
		}
		v.core[i] = n
	}
	if hasPre {
		if pre == "" {
			return v, false
		}
		v.pre = strings.Split(pre, ".")
	}
	return v, true
}

// comparePre is semver's rule: a release is above any of its pre-releases; identifiers
// compare one by one, numbers numerically and below words, and a longer list wins a tie.
func comparePre(a, b []string) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	}
	for i := range min(len(a), len(b)) {
		na, errA := strconv.ParseUint(a[i], 10, 64)
		nb, errB := strconv.ParseUint(b[i], 10, 64)
		switch {
		case errA == nil && errB == nil:
			if na != nb {
				if na < nb {
					return -1
				}
				return 1
			}
		case errA == nil:
			return -1
		case errB == nil:
			return 1
		default:
			if c := strings.Compare(a[i], b[i]); c != 0 {
				return c
			}
		}
	}
	switch {
	case len(a) < len(b):
		return -1
	case len(a) > len(b):
		return 1
	}
	return 0
}
