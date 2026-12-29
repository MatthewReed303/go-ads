// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/otfabric/go-ads/adscodec"
)

// Registry is the registry of Windows on a TwinCAT device. This is experimental:
// the requests come from the source of AdsLib, and only [Registry.Data] was seen in
// recordings of devices.
//
// A key is a path below a root, with backslashes and without the root, such as
// `Software\Beckhoff\TwinCAT3`. Names are ASCII when they are sent.
type Registry struct{ d *Device }

// Registry returns the registry of the device.
func (s *SystemService) Registry() *Registry { return &Registry{s.d} }

const (
	registryNameLen  = 1 << 10
	registryValueLen = 1 << 16
)

func registryKey(op string, root adscodec.RegistryRoot, key string) ([]byte, error) {
	b, err := adscodec.AppendRegistryName(nil, key)
	if err == nil && root > adscodec.RegistryClassesRoot {
		err = fmt.Errorf("%w: %s", adscodec.ErrValue, root)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %w", op, ErrNotSent, err)
	}
	return b, nil
}

// list asks for what is below a key until the device says that there is no more.
func (r *Registry) list(ctx context.Context, op string, root adscodec.RegistryRoot, key string, first uint32, length int, add func([]byte) error) error {
	path, err := registryKey(op, root, key)
	if err != nil {
		return err
	}
	size := 0
	for i := uint32(0); ; i++ {
		b, err := r.d.ReadWrite(ctx, root.Group(), first+i, length, path)
		if errors.Is(err, adscodec.CodeNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", op, err)
		}
		if limit := r.d.c.cfg.limits.FileEntries; int64(i) >= int64(limit) {
			return r.d.over(fmt.Errorf("%s: %w: more than %d entries", op, ErrLimit, limit))
		}
		if size += len(b); size > r.d.c.cfg.limits.Memory {
			return r.d.over(fmt.Errorf("%s: %w: more than %d bytes", op, ErrLimit, r.d.c.cfg.limits.Memory))
		}
		if err := add(b); err != nil {
			return r.d.invalid(op, err)
		}
	}
}

// Keys reads the names of the keys below a key, one request for each. A key that
// is not there looks like one without keys. At most [Limits].FileEntries, with
// [Limits].Memory bytes together.
func (r *Registry) Keys(ctx context.Context, root adscodec.RegistryRoot, key string) ([]string, error) {
	var all []string
	err := r.list(ctx, "registry keys", root, key, adscodec.OffsetRegistryKeys, registryNameLen, func(b []byte) error {
		name, _, ok := bytes.Cut(b, []byte{0})
		if !ok {
			return fmt.Errorf("%w: a name without an end", adscodec.ErrMalformed)
		}
		all = append(all, string(name))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return all, nil
}

// Values reads the values of a key, one request for each. A key that is not there
// looks like one without values. At most [Limits].FileEntries, with [Limits].Memory
// bytes together.
func (r *Registry) Values(ctx context.Context, root adscodec.RegistryRoot, key string) ([]adscodec.RegistryValue, error) {
	var all []adscodec.RegistryValue
	err := r.list(ctx, "registry values", root, key, adscodec.OffsetRegistryValues, registryValueLen, func(b []byte) error {
		v, err := adscodec.ParseRegistryValue(b)
		all = append(all, v)
		return err
	})
	if err != nil {
		return nil, err
	}
	return all, nil
}

// Data reads the bytes of one value by its name. The device does not tell the type
// here; [Registry.Values] has it. TwinCAT answers a value that is not there with
// an error, or with no bytes. Without a name nothing is sent: the request would be one for a
// list. [Registry.Values] has the default value of a key.
func (r *Registry) Data(ctx context.Context, root adscodec.RegistryRoot, key, name string) ([]byte, error) {
	const op = "registry data"
	b, err := registryKey(op, root, key)
	if err == nil && name == "" {
		err = fmt.Errorf("%s: %w: %w: a value without a name", op, ErrNotSent, adscodec.ErrValue)
	}
	if err == nil {
		b, err = adscodec.AppendRegistryName(b, name)
		if err != nil {
			err = fmt.Errorf("%s: %w: %w", op, ErrNotSent, err)
		}
	}
	if err != nil {
		return nil, err
	}
	if b, err = r.d.ReadWrite(ctx, root.Group(), 0, registryValueLen, b); err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	return b, nil
}

// SetValue writes a value, and makes the key when it is not there. The value that was
// there is gone: read it before when it matters. Some values decide how the computer
// starts, or who may use it.
func (r *Registry) SetValue(ctx context.Context, root adscodec.RegistryRoot, key string, v adscodec.RegistryValue) error {
	const op = "write a registry value"
	if _, err := registryKey(op, root, key); err != nil {
		return err
	}
	if key == "" {
		return fmt.Errorf("%s: %w: %w: no key", op, ErrNotSent, adscodec.ErrValue)
	}
	b, err := adscodec.AppendRegistryWrite(nil, key, v)
	if err != nil {
		return fmt.Errorf("%s: %w: %w", op, ErrNotSent, err)
	}
	return changing(op, r.d.Write(ctx, root.Group(), 0, b))
}

// DeleteKey says which key [Registry.DeleteKey] deletes.
type DeleteKey struct {
	Root    adscodec.RegistryRoot
	Key     string // with two parts or more
	Confirm bool   // has to be true: everything below the key goes too
}

// DeleteKey deletes a key with everything below it. Nothing brings it back, and the
// client does not look at what is there.
func (r *Registry) DeleteKey(ctx context.Context, k DeleteKey) error {
	const op = "delete a registry key"
	if err := confirmed(op, k.Confirm); err != nil {
		return err
	}
	b, err := registryKey(op, k.Root, k.Key)
	if err != nil {
		return err
	}
	if parts := strings.Split(k.Key, `\`); len(parts) < 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return fmt.Errorf("%s: %w: %w: the path has fewer than two parts", op, ErrNotSent, adscodec.ErrValue)
	}
	return changing(op, r.d.Write(ctx, k.Root.DeleteGroup(), 0, b))
}
