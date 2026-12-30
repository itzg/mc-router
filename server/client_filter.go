package server

import (
	"net/netip"
	"strings"
	"sync/atomic"

	"github.com/pkg/errors"
)

type addrMatcher struct {
	addrs    []netip.Addr
	prefixes []netip.Prefix
}

func newAddrMatcher(filters []string) (*addrMatcher, error) {
	addrs := make([]netip.Addr, 0)
	prefixes := make([]netip.Prefix, 0)

	for _, filter := range filters {
		if strings.Contains(filter, "/") {
			prefix, err := netip.ParsePrefix(filter)
			if err != nil {
				return nil, err
			}
			prefixes = append(prefixes, prefix)
		} else {
			addr, err := netip.ParseAddr(filter)
			if err != nil {
				return nil, err
			}
			addrs = append(addrs, addr)
		}
	}

	return &addrMatcher{
		addrs:    addrs,
		prefixes: prefixes,
	}, nil
}

func (a *addrMatcher) Match(addr netip.Addr) bool {
	// A client on a dual-stack listener arrives as an IPv4-mapped address
	// such as ::ffff:127.0.0.1, and a filter entry can be written that way
	// too. Compare the unmapped form as well so both spellings of an IPv4
	// address match the same entries. Prefix.Contains does not do this
	// itself: 127.0.0.0/8 does not contain ::ffff:127.0.0.1.
	unmapped := addr.Unmap()
	for _, candidate := range a.addrs {
		if candidate.Unmap() == unmapped {
			return true
		}
	}
	// The mapped spelling of the client, for prefixes written that way
	// (such as ::ffff:192.168.1.0/120) when the client arrived as IPv4.
	mapped := addr
	if unmapped.Is4() {
		v4 := unmapped.As4()
		mapped = netip.AddrFrom16([16]byte{10: 0xff, 11: 0xff, 12: v4[0], 13: v4[1], 14: v4[2], 15: v4[3]})
	}
	for _, p := range a.prefixes {
		if p.Contains(addr) || p.Contains(unmapped) || p.Contains(mapped) {
			return true
		}
	}
	return false
}

func (a *addrMatcher) Empty() bool {
	return a == nil || (len(a.addrs) == 0 && len(a.prefixes) == 0)
}

type clientFilterRules struct {
	allow *addrMatcher
	deny  *addrMatcher
}

// ClientFilter performs allow/deny filtering of client IP addresses
type ClientFilter struct {
	rules atomic.Pointer[clientFilterRules]
}

func NewClientFilterAllowAll() *ClientFilter {
	filter := &ClientFilter{}
	filter.rules.Store(&clientFilterRules{
		allow: &addrMatcher{},
		deny:  &addrMatcher{},
	})
	return filter
}

// NewClientFilter provides a mechanism to evaluate client IP addresses and determine if
// they should be allowed access or not.
// The allows and denies can each or both be nil or netip.ParseAddr allowed values.
func NewClientFilter(allows []string, denies []string) (*ClientFilter, error) {
	rules, err := newClientFilterRules(allows, denies)
	if err != nil {
		return nil, err
	}
	filter := &ClientFilter{}
	filter.rules.Store(rules)
	return filter, nil
}

func newClientFilterRules(allows []string, denies []string) (*clientFilterRules, error) {
	allow, err := newAddrMatcher(allows)
	if err != nil {
		return nil, errors.Wrap(err, "invalid allow filter")
	}
	deny, err := newAddrMatcher(denies)
	if err != nil {
		return nil, errors.Wrap(err, "invalid deny filter")
	}
	return &clientFilterRules{
		allow: allow,
		deny:  deny,
	}, nil
}

// Update replaces the filter rules atomically. Invalid input leaves the
// existing rules in place.
func (f *ClientFilter) Update(allows []string, denies []string) error {
	rules, err := newClientFilterRules(allows, denies)
	if err != nil {
		return err
	}
	f.rules.Store(rules)
	return nil
}

// Allow determines if this filter allows the given address
// where addrStr is a netip.ParseAddr allowed address
func (f *ClientFilter) Allow(addrPort netip.AddrPort) bool {
	rules := f.rules.Load()
	if rules == nil {
		return true
	}
	if !rules.allow.Empty() {
		matched := rules.allow.Match(addrPort.Addr())
		return matched
	}
	if !rules.deny.Empty() {
		matched := rules.deny.Match(addrPort.Addr())
		return !matched
	}

	return true
}
