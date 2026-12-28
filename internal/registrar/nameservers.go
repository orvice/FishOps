package registrar

import (
	"sort"
	"strings"
)

const (
	// MinNameservers and MaxNameservers bound a submitted set. A registry needs at
	// least two nameservers to be delegable, and no registry accepts a dozen.
	MinNameservers = 2
	MaxNameservers = 12
	// maxHostnameLength is the DNS name limit from RFC 1035.
	maxHostnameLength = 253
	// maxLabelLength is the per-label limit from RFC 1035.
	maxLabelLength = 63
)

// NormalizeDomain lowercases and trims a domain and rejects anything that is not
// a plain two-or-more-label hostname.
//
// The strictness is the point: the value is interpolated into a registrar URL
// path, so a value carrying a slash, a query, a fragment, a scheme or userinfo
// must never reach the client. A wildcard or an IP is also refused, because
// neither is a domain whose delegation can be edited.
func NormalizeDomain(raw string) (string, error) {
	domain := strings.ToLower(strings.TrimSpace(raw))
	domain = strings.TrimSuffix(domain, ".")
	if domain == "" {
		return "", ErrInvalidDomain
	}
	if strings.ContainsAny(domain, "/\\?#@: ") {
		return "", ErrInvalidDomain
	}
	if !validHostname(domain) {
		return "", ErrInvalidDomain
	}
	// A single label is not a registrable domain; delegation is edited per zone.
	if strings.Count(domain, ".") < 1 {
		return "", ErrInvalidDomain
	}
	return domain, nil
}

// NormalizeNameservers validates and canonicalizes a desired set.
//
// Every entry is lowercased, trailing dots are dropped, and the result is sorted
// and de-duplicated so the reviewed diff and the stored plan compare as sets. The
// registry treats the set as unordered, so comparing ordered lists would report
// phantom differences forever.
func NormalizeNameservers(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, entry := range raw {
		ns := strings.ToLower(strings.TrimSpace(entry))
		ns = strings.TrimSuffix(ns, ".")
		if ns == "" {
			continue
		}
		if strings.ContainsAny(ns, "/\\?#@: ") {
			return nil, ErrInvalidNameserver
		}
		if !validHostname(ns) {
			return nil, ErrInvalidNameserver
		}
		// A nameserver must be a hostname with at least two labels; a bare label
		// would be resolved relative to a search domain nobody specified.
		if strings.Count(ns, ".") < 1 {
			return nil, ErrInvalidNameserver
		}
		if _, dup := seen[ns]; dup {
			return nil, ErrDuplicateNameserver
		}
		seen[ns] = struct{}{}
		out = append(out, ns)
	}
	if len(out) < MinNameservers || len(out) > MaxNameservers {
		return nil, ErrNameserverCount
	}
	sort.Strings(out)
	return out, nil
}

// NormalizeReadNameservers canonicalizes a set read from the registry without
// imposing the submission rules: an existing delegation may legitimately be a
// single nameserver, and refusing to display it would hide the real state.
func NormalizeReadNameservers(raw []string) []string {
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, entry := range raw {
		ns := strings.ToLower(strings.TrimSpace(entry))
		ns = strings.TrimSuffix(ns, ".")
		if ns == "" {
			continue
		}
		if _, dup := seen[ns]; dup {
			continue
		}
		seen[ns] = struct{}{}
		out = append(out, ns)
	}
	sort.Strings(out)
	return out
}

// normalizeNameservers is the read-side helper used by the client.
func normalizeNameservers(raw []string) []string { return NormalizeReadNameservers(raw) }

// DiffNameservers reports the entries added and removed between two normalized
// sets, both sorted.
func DiffNameservers(current, desired []string) (added, removed []string) {
	currentSet := make(map[string]struct{}, len(current))
	for _, ns := range current {
		currentSet[ns] = struct{}{}
	}
	desiredSet := make(map[string]struct{}, len(desired))
	for _, ns := range desired {
		desiredSet[ns] = struct{}{}
	}
	for _, ns := range desired {
		if _, ok := currentSet[ns]; !ok {
			added = append(added, ns)
		}
	}
	for _, ns := range current {
		if _, ok := desiredSet[ns]; !ok {
			removed = append(removed, ns)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

// SetsEqual compares two sets as sets. Order and case never matter.
func SetsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	as := NormalizeReadNameservers(a)
	bs := NormalizeReadNameservers(b)
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		if as[i] != bs[i] {
			return false
		}
	}
	return true
}

// validHostname applies the RFC 1035 label rules: letters, digits and hyphens,
// no leading or trailing hyphen in a label, bounded lengths.
func validHostname(name string) bool {
	if len(name) > maxHostnameLength {
		return false
	}
	if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") {
		return false
	}
	labels := strings.Split(name, ".")
	for _, label := range labels {
		if label == "" || len(label) > maxLabelLength {
			return false
		}
		if strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			switch {
			case r >= 'a' && r <= 'z':
			case r >= '0' && r <= '9':
			case r == '-':
			default:
				return false
			}
		}
	}
	// An all-numeric last label is an IP literal, not a domain.
	tld := labels[len(labels)-1]
	if !strings.ContainsAny(tld, "abcdefghijklmnopqrstuvwxyz") {
		return false
	}
	return true
}
