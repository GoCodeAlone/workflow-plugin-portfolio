package deps

import (
	"fmt"
	"strconv"
	"strings"
)

// Semver represents a parsed semantic version (major.minor.patch[-prerelease]).
type Semver struct {
	Major      int
	Minor      int
	Patch      int
	Prerelease string
}

// ParseSemver parses a version string with an optional leading "v" prefix
// (e.g. "v0.93.0", "0.86.1", "v1.2.3-rc.1"). Returns an error if the string is
// not a concrete semantic version (for example branch refs, SHAs, or "latest").
func ParseSemver(raw string) (Semver, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "v")
	if s == "" {
		return Semver{}, fmt.Errorf("empty semver")
	}
	// Strip build metadata (+...).
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return Semver{}, fmt.Errorf("invalid semver %q", raw)
	}
	maj, err := strconv.Atoi(parts[0])
	if err != nil || maj < 0 {
		return Semver{}, fmt.Errorf("invalid semver major %q", raw)
	}
	min, err := strconv.Atoi(parts[1])
	if err != nil || min < 0 {
		return Semver{}, fmt.Errorf("invalid semver minor %q", raw)
	}
	patch := 0
	if len(parts) == 3 {
		patch, err = strconv.Atoi(parts[2])
		if err != nil || patch < 0 {
			return Semver{}, fmt.Errorf("invalid semver patch %q", raw)
		}
	}
	return Semver{Major: maj, Minor: min, Patch: patch, Prerelease: pre}, nil
}

// CompareSemver returns -1 if a < b, 0 if a == b, and +1 if a > b.
func CompareSemver(a, b Semver) int {
	if a.Major != b.Major {
		if a.Major < b.Major {
			return -1
		}
		return 1
	}
	if a.Minor != b.Minor {
		if a.Minor < b.Minor {
			return -1
		}
		return 1
	}
	if a.Patch != b.Patch {
		if a.Patch < b.Patch {
			return -1
		}
		return 1
	}
	// Stable release > prerelease of same core version.
	switch {
	case a.Prerelease == b.Prerelease:
		return 0
	case a.Prerelease == "":
		return 1
	case b.Prerelease == "":
		return -1
	case a.Prerelease < b.Prerelease:
		return -1
	default:
		return 1
	}
}

// SatisfiesConstraint checks whether actual satisfies a minimal semver
// constraint string: exact ("1.2.3" / "=1.2.3"), ">=", ">", "<=", "<", "^", or
// "~", or comma-separated clauses (e.g. ">=0.86.1, <1.0.0").
func SatisfiesConstraint(actualVersion, constraint string) (bool, error) {
	actual, err := ParseSemver(actualVersion)
	if err != nil {
		return false, err
	}
	clauses := strings.Split(strings.TrimSpace(constraint), ",")
	for _, rawClause := range clauses {
		clause := strings.TrimSpace(rawClause)
		if clause == "" {
			continue
		}
		ok, cErr := satisfiesSingleClause(actual, clause)
		if cErr != nil {
			return false, cErr
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func satisfiesSingleClause(actual Semver, clause string) (bool, error) {
	switch {
	case strings.HasPrefix(clause, ">="):
		target, err := ParseSemver(strings.TrimSpace(clause[2:]))
		if err != nil {
			return false, err
		}
		return CompareSemver(actual, target) >= 0, nil
	case strings.HasPrefix(clause, "<="):
		target, err := ParseSemver(strings.TrimSpace(clause[2:]))
		if err != nil {
			return false, err
		}
		return CompareSemver(actual, target) <= 0, nil
	case strings.HasPrefix(clause, ">"):
		target, err := ParseSemver(strings.TrimSpace(clause[1:]))
		if err != nil {
			return false, err
		}
		return CompareSemver(actual, target) > 0, nil
	case strings.HasPrefix(clause, "<"):
		target, err := ParseSemver(strings.TrimSpace(clause[1:]))
		if err != nil {
			return false, err
		}
		return CompareSemver(actual, target) < 0, nil
	case strings.HasPrefix(clause, "^"):
		target, err := ParseSemver(strings.TrimSpace(clause[1:]))
		if err != nil {
			return false, err
		}
		if CompareSemver(actual, target) < 0 {
			return false, nil
		}
		var upper Semver
		switch {
		case target.Major > 0:
			upper = Semver{Major: target.Major + 1}
		case target.Minor > 0:
			upper = Semver{Major: 0, Minor: target.Minor + 1}
		default:
			upper = Semver{Major: 0, Minor: 0, Patch: target.Patch + 1}
		}
		return CompareSemver(actual, upper) < 0, nil
	case strings.HasPrefix(clause, "~"):
		target, err := ParseSemver(strings.TrimSpace(clause[1:]))
		if err != nil {
			return false, err
		}
		if CompareSemver(actual, target) < 0 {
			return false, nil
		}
		upper := Semver{Major: target.Major, Minor: target.Minor + 1}
		return CompareSemver(actual, upper) < 0, nil
	default:
		trimmed := strings.TrimSpace(strings.TrimPrefix(clause, "="))
		target, err := ParseSemver(trimmed)
		if err != nil {
			return false, err
		}
		return CompareSemver(actual, target) == 0, nil
	}
}
