// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/otfabric/go-ads/adscodec"
)

// RegistryOptions says what clients may do with a [Registry]. They may always read.
type RegistryOptions struct {
	Write  bool // set values, and make keys with them
	Delete bool // delete keys

	// The limits, for clients and for the application. A zero one means the default.

	Keys   int // 10,000
	Values int // 100,000
	Bytes  int // of all names and data; 64 MiB
}

// Registry is a registry in memory, for [Server.ServeRegistry]. It has nothing to do with
// the registry of this computer. Its methods may be called from any goroutine. Names are ASCII,
// and equal without regard to case.
type Registry struct {
	opts RegistryOptions

	mu                  sync.Mutex
	roots               [3]registryKey
	keys, values, bytes int
}

type registryKey struct {
	name   string
	keys   []*registryKey // sorted
	values []adscodec.RegistryValue
	places map[string]int // of the values, by their names in lower case
}

const (
	maxRegistryPath  = 1 << 10
	maxRegistryDepth = 32
	maxRegistryData  = 1 << 16
)

// ErrRegistry reports a key or value that cannot be in a [Registry], or is not there.
var ErrRegistry = errors.New("ads: registry")

// NewRegistry returns an empty registry.
func NewRegistry(opts RegistryOptions) (*Registry, error) {
	opts.Keys, opts.Values, opts.Bytes = cmp.Or(opts.Keys, 10_000), cmp.Or(opts.Values, 100_000), cmp.Or(opts.Bytes, 64<<20)
	if min(opts.Keys, opts.Values, opts.Bytes) < 0 {
		return nil, fmt.Errorf("%w: a limit is negative", ErrRegistry)
	}
	return &Registry{opts: opts}, nil
}

func (r *Registry) root(root adscodec.RegistryRoot) (*registryKey, error) {
	if int(root) >= len(r.roots) {
		return nil, fmt.Errorf("%w: %s", ErrRegistry, root)
	}
	return &r.roots[root], nil
}

// registryPath splits the path of a key.
func registryPath(key string) ([]string, error) {
	if len(key) <= maxRegistryPath { // before anything is made from it
		parts := strings.Split(key, `\`)
		if _, err := adscodec.AppendRegistryName(nil, key); err == nil && len(parts) <= maxRegistryDepth && !slices.Contains(parts, "") {
			return parts, nil
		}
	}
	return nil, fmt.Errorf("%w: the path of a key has 1 to %d names, that are not empty, in %d characters", ErrRegistry, maxRegistryDepth, maxRegistryPath)
}

func (k *registryKey) find(name string) (int, bool) {
	return slices.BinarySearchFunc(k.keys, strings.ToLower(name), func(k *registryKey, name string) int { return strings.Compare(strings.ToLower(k.name), name) })
}

func (k *registryKey) value(name string) int {
	if at, ok := k.places[strings.ToLower(name)]; ok {
		return at
	}
	return -1
}

// lookup returns the key above the one with a path, its place there, and whether it exists.
func (k *registryKey) lookup(path []string) (parent *registryKey, at int, ok bool) {
	for i, name := range path {
		if at, ok = k.find(name); !ok {
			return nil, 0, false
		}
		if parent = k; i < len(path)-1 {
			k = k.keys[at]
		}
	}
	return parent, at, true
}

func (r *Registry) keyLocked(root adscodec.RegistryRoot, key string) (*registryKey, error) {
	k, err := r.root(root)
	if err != nil || key == "" {
		return k, err
	}
	path, err := registryPath(key)
	if err != nil {
		return nil, err
	}
	parent, at, ok := k.lookup(path)
	if !ok {
		return nil, fmt.Errorf("%w: %s has no key %q: %w", ErrRegistry, root, key, adscodec.CodeNotFound)
	}
	return parent.keys[at], nil
}

func registrySize(v adscodec.RegistryValue) int { return len(v.Name) + len(v.Data) }

// SetValue writes a value, and makes the key when it is not there.
func (r *Registry) SetValue(root adscodec.RegistryRoot, key string, v adscodec.RegistryValue) error {
	fits := len(v.Name) <= maxRegistryPath && len(v.Data) <= maxRegistryData
	if fits { // before anything is made from it
		_, err := adscodec.AppendRegistryName(nil, v.Name)
		fits = err == nil
	}
	if !fits {
		return fmt.Errorf("%w: the name of a value is ASCII, with %d characters at most, and its data have %d bytes at most", ErrRegistry, maxRegistryPath, maxRegistryData)
	}
	if err := v.Check(); err != nil {
		return fmt.Errorf("%w: %w", ErrRegistry, err)
	}
	path, err := registryPath(key)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	k, err := r.root(root)
	if err != nil {
		return err
	}
	// Nothing is changed when it does not fit.
	missing, size := path, registrySize(v)
	for len(missing) > 0 {
		at, ok := k.find(missing[0])
		if !ok {
			break
		}
		k, missing = k.keys[at], missing[1:]
	}
	for _, name := range missing {
		size += len(name)
	}
	added, at := 1, k.value(v.Name)
	if len(missing) > 0 {
		at = -1
	}
	if at >= 0 {
		added, size = 0, size-registrySize(k.values[at])
	}
	if r.keys+len(missing) > r.opts.Keys || r.values+added > r.opts.Values || r.bytes+size > r.opts.Bytes {
		return fmt.Errorf("%w: full: %w", ErrRegistry, adscodec.CodeNoMemory)
	}
	for _, name := range missing {
		i, _ := k.find(name)
		next := &registryKey{name: name}
		k.keys = slices.Insert(k.keys, i, next)
		k = next
	}
	r.keys, r.values, r.bytes = r.keys+len(missing), r.values+added, r.bytes+size
	v.Data = bytes.Clone(v.Data)
	if at >= 0 {
		v.Name = k.values[at].Name
		k.values[at] = v
	} else {
		if k.places == nil {
			k.places = map[string]int{}
		}
		k.places[strings.ToLower(v.Name)] = len(k.values)
		k.values = append(k.values, v)
	}
	return nil
}

// Keys returns the names of the keys below a key; an empty one is the root.
func (r *Registry) Keys(root adscodec.RegistryRoot, key string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k, err := r.keyLocked(root, key)
	if err != nil {
		return nil, err
	}
	all := make([]string, len(k.keys))
	for i, k := range k.keys {
		all[i] = k.name
	}
	return all, nil
}

// Values returns the values of a key.
func (r *Registry) Values(root adscodec.RegistryRoot, key string) ([]adscodec.RegistryValue, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k, err := r.keyLocked(root, key)
	if err != nil {
		return nil, err
	}
	all := slices.Clone(k.values)
	for i := range all {
		all[i].Data = bytes.Clone(all[i].Data)
	}
	return all, nil
}

// DeleteKey deletes a key with everything below it.
func (r *Registry) DeleteKey(root adscodec.RegistryRoot, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	path, err := registryPath(key)
	if err != nil {
		return err
	}
	k, err := r.root(root)
	if err != nil {
		return err
	}
	parent, at, ok := k.lookup(path)
	if !ok {
		return fmt.Errorf("%w: %s has no key %q: %w", ErrRegistry, root, key, adscodec.CodeNotFound)
	}
	r.forgetLocked(parent.keys[at])
	parent.keys = slices.Delete(parent.keys, at, at+1)
	return nil
}

func (r *Registry) forgetLocked(k *registryKey) {
	r.keys--
	r.bytes -= len(k.name)
	r.values -= len(k.values)
	for _, v := range k.values {
		r.bytes -= registrySize(v)
	}
	for _, k := range k.keys {
		r.forgetLocked(k)
	}
}

// ServeRegistry gives clients the registry in r, or takes it away with nil. TwinCAT has it
// at AMS port [adscodec.PortSystemService]. This is experimental: the requests come from the
// source of AdsLib.
func (s *Server) ServeRegistry(r *Registry) error {
	if r == nil {
		return s.serve("registry")
	}
	var all []service
	for root := range adscodec.RegistryRoot(len(r.roots)) {
		all = append(all, service{root.Group(), nil, func(_ context.Context, q Request) ([]byte, error) { return r.request(root, q) }, always})
		if r.opts.Delete {
			all = append(all, service{root.DeleteGroup(), nil, func(_ context.Context, q Request) ([]byte, error) { return nil, r.remove(root, q) }, nil})
		}
	}
	return s.serve("registry", all...)
}

// refused returns the code for a client. What has none is wrong in the request.
func refused(err error) error {
	if _, ok := errors.AsType[adscodec.ReturnCode](err); err == nil || ok {
		return err
	}
	return adscodec.CodeInvalidData
}

func (r *Registry) remove(root adscodec.RegistryRoot, q Request) error {
	key, rest, ok := bytes.Cut(q.Data, []byte{0})
	if !ok || len(rest) > 0 || q.Command != adscodec.CmdWrite {
		return adscodec.CodeInvalidSize
	}
	if q.Offset != 0 {
		return adscodec.CodeInvalidIndexOffset
	}
	return refused(r.DeleteKey(root, string(key)))
}

func (r *Registry) request(root adscodec.RegistryRoot, q Request) ([]byte, error) {
	if q.Command == adscodec.CmdWrite {
		if !r.opts.Write {
			return nil, adscodec.CodeInvalidAccess
		}
		if q.Offset != 0 {
			return nil, adscodec.CodeInvalidIndexOffset
		}
		key, v, err := adscodec.ParseRegistryWrite(q.Data)
		if err != nil {
			return nil, adscodec.CodeInvalidSize
		}
		return nil, refused(r.SetValue(root, key, v))
	}
	key, rest, ok := bytes.Cut(q.Data, []byte{0})
	if !ok {
		return nil, adscodec.CodeInvalidSize
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	k, err := r.keyLocked(root, string(key))
	if err != nil {
		return nil, refused(err)
	}
	if len(rest) > 0 { // one value by name, as it was recorded
		name, rest, ok := bytes.Cut(rest, []byte{0})
		if !ok || len(rest) > 0 || q.Offset != 0 {
			return nil, adscodec.CodeInvalidSize
		}
		i := k.value(string(name))
		if i < 0 {
			return nil, adscodec.CodeNotFound
		}
		return fixed(q, bytes.Clone(k.values[i].Data))
	}
	if i := q.Offset - adscodec.OffsetRegistryValues; q.Offset >= adscodec.OffsetRegistryValues {
		if uint64(i) >= uint64(len(k.values)) {
			return nil, adscodec.CodeNotFound
		}
		b, _ := k.values[i].Append(nil) // SetValue has checked the name
		return fixed(q, b)
	}
	if uint64(q.Offset) >= uint64(len(k.keys)) {
		return nil, adscodec.CodeNotFound
	}
	return fixed(q, encodeText(k.keys[q.Offset].name))
}
