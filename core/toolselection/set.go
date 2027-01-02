// Package toolselection implements immutable tool selections. A catalog type fixes
// the namespace even for a zero Set or when decoding persisted names.
package toolselection

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
)

type Group string

type Catalog interface {
	Known(string) bool
	Members(Group) ([]string, bool)
}

// The zero Set inherits the host's selection. None explicitly disables tools.
// Keep construction errors until validation so a misspelled exclusion fails closed.
type Set[C Catalog] struct {
	names []string
	err   error
}

func None[C Catalog]() Set[C] { return Set[C]{names: []string{}} }

func Only[C Catalog](names ...string) Set[C] {
	var c C
	s := None[C]()
	for _, name := range names {
		if !c.Known(name) {
			s.err = fmt.Errorf("unknown built-in tool %q", name)
			return s
		}
	}
	s.names = append(s.names, names...)
	return s.sorted()
}

func (s Set[C]) sorted() Set[C] {
	slices.Sort(s.names)
	s.names = slices.Compact(s.names)
	return s
}

func (s Set[C]) With(groups ...Group) Set[C] {
	if s.err != nil {
		return s
	}
	s.names = append([]string{}, s.names...)
	var c C
	for _, group := range groups {
		names, ok := c.Members(group)
		if !ok {
			s.err = fmt.Errorf("unknown tool group %q", group)
			return s
		}
		s.names = append(s.names, names...)
	}
	return s.sorted()
}

func (s Set[C]) Without(names ...string) Set[C] {
	if s.err != nil {
		return s
	}
	remove := Only[C](names...)
	if remove.err != nil {
		return remove
	}
	s.names = slices.DeleteFunc(append([]string{}, s.names...), func(n string) bool {
		_, found := slices.BinarySearch(remove.names, n)
		return found
	})
	return s
}

func (s Set[C]) Names() []string { return slices.Clone(s.names) }
func (s Set[C]) IsSet() bool     { return s.names != nil }
func (s Set[C]) Validate() error { return s.err }

// MarshalJSON freezes resolved membership across changes to preset definitions.
func (s Set[C]) MarshalJSON() ([]byte, error) {
	if s.err != nil {
		return nil, s.err
	}
	return json.Marshal(s.names)
}

func (s *Set[C]) UnmarshalJSON(b []byte) error {
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		*s = Set[C]{}
		return nil
	}
	var names []string
	if err := json.Unmarshal(b, &names); err != nil {
		return err
	}
	decoded := Only[C](names...)
	if decoded.err != nil {
		return decoded.err
	}
	*s = decoded
	return nil
}
