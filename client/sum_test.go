// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-ads/adscodec"
)

func TestSum(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		dev, ctx := c.Device(plcAddr), t.Context()
		for _, s := range []struct {
			name, request string
			answer        []byte
			do            func() ([]adscodec.SumResult, error)
			want          []adscodec.SumResult
		}{
			{"read", "80f00000 02000000 0b000000 18000000" + "20400000 01000000 01000000" + "20400000 05000000 02000000",
				[]byte{0, 0, 0, 0, 3, 7, 0, 0, 7, 0, 0},
				func() ([]adscodec.SumResult, error) {
					return dev.SumRead(ctx, []adscodec.ReadRequest{{Group: 0x4020, Offset: 1, Length: 1}, {Group: 0x4020, Offset: 5, Length: 2}})
				},
				[]adscodec.SumResult{{Data: []byte{7}}, {Code: adscodec.CodeInvalidIndexOffset}}},
			{"read with lengths", "83f00000 02000000 13000000 18000000" + "20400000 01000000 01000000" + "20400000 05000000 02000000",
				[]byte{0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 7, 8, 0},
				func() ([]adscodec.SumResult, error) {
					return dev.SumReadEx(ctx, []adscodec.ReadRequest{{Group: 0x4020, Offset: 1, Length: 1}, {Group: 0x4020, Offset: 5, Length: 2}})
				},
				[]adscodec.SumResult{{Data: []byte{7}}, {Data: []byte{8}}}},
			{"read what is there", "84f00000 02000000 13000000 18000000" + "20400000 01000000 01000000" + "20400000 05000000 02000000",
				[]byte{0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 7, 8},
				func() ([]adscodec.SumResult, error) {
					return dev.SumReadEx2(ctx, []adscodec.ReadRequest{{Group: 0x4020, Offset: 1, Length: 1}, {Group: 0x4020, Offset: 5, Length: 2}})
				},
				[]adscodec.SumResult{{Data: []byte{7}}, {Data: []byte{8}}}},
			{"write", "81f00000 02000000 08000000 1b000000" + "20400000 01000000 01000000" + "20400000 05000000 02000000" + "09 0102",
				[]byte{4, 7, 0, 0, 0, 0, 0, 0},
				func() ([]adscodec.SumResult, error) {
					return dev.SumWrite(ctx, []adscodec.WriteRequest{{Group: 0x4020, Offset: 1, Data: []byte{9}}, {Group: 0x4020, Offset: 5, Data: []byte{1, 2}}})
				},
				[]adscodec.SumResult{{Code: adscodec.CodeInvalidAccess}, {}}},
			{"read-write", "82f00000 01000000 0c000000 12000000" + "03f00000 00000000 04000000 02000000" + "6100",
				[]byte{0, 0, 0, 0, 2, 0, 0, 0, 5, 6},
				func() ([]adscodec.SumResult, error) {
					return dev.SumReadWrite(ctx, []adscodec.ReadWriteRequest{{Group: 0xF003, ReadLength: 4, Data: []byte("a\x00")}})
				},
				[]adscodec.SumResult{{Data: []byte{5, 6}}}},
		} {
			go func() {
				h, b := d.next()
				if want, _ := hex.DecodeString(strings.ReplaceAll(s.request, " ", "")); h.Command != adscodec.CmdReadWrite || !bytes.Equal(b, want) {
					t.Errorf("%s: command %d, %x", s.name, h.Command, b)
				}
				d.send(answerTo(h), counted(s.answer...))
			}()
			if got, err := s.do(); err != nil || !reflect.DeepEqual(got, s.want) {
				t.Errorf("%s: %v, %v", s.name, got, err)
			}
		}
	})
}

// calls has every sum command with n items.
func sumCalls(ctx context.Context, dev *Device, n int) map[string]func() ([]adscodec.SumResult, error) {
	return map[string]func() ([]adscodec.SumResult, error){
		"read":               func() ([]adscodec.SumResult, error) { return dev.SumRead(ctx, make([]adscodec.ReadRequest, n)) },
		"read with lengths":  func() ([]adscodec.SumResult, error) { return dev.SumReadEx(ctx, make([]adscodec.ReadRequest, n)) },
		"read what is there": func() ([]adscodec.SumResult, error) { return dev.SumReadEx2(ctx, make([]adscodec.ReadRequest, n)) },
		"write":              func() ([]adscodec.SumResult, error) { return dev.SumWrite(ctx, make([]adscodec.WriteRequest, n)) },
		"read-write": func() ([]adscodec.SumResult, error) {
			return dev.SumReadWrite(ctx, make([]adscodec.ReadWriteRequest, n))
		},
	}
}

func TestSumErrors(t *testing.T) {
	run(t, []Option{WithLimits(Limits{SumItems: 3, FrameData: 1000})}, func(t *testing.T, c *Client, d *device) {
		dev, ctx := c.Device(plcAddr), t.Context()
		for name, do := range sumCalls(ctx, dev, 0) { // nothing is sent: the device does not answer
			if got, err := do(); got != nil || err != nil {
				t.Errorf("%s of nothing: %v, %v", name, got, err)
			}
		}
		refused := sumCalls(ctx, dev, 4)
		refused["answer too long"] = func() ([]adscodec.SumResult, error) {
			return dev.SumRead(ctx, []adscodec.ReadRequest{{Length: 1<<32 - 1}, {Length: 9}})
		}
		refused["request too long"] = func() ([]adscodec.SumResult, error) {
			return dev.SumWrite(ctx, []adscodec.WriteRequest{{Data: make([]byte, 973)}})
		}
		for name, do := range refused {
			_, err := do()
			if !errors.Is(err, ErrLimit) || !errors.Is(err, ErrNotSent) {
				t.Errorf("%s: %v", name, err)
			}
		}
		answers := func(answer []byte, targets ...error) {
			t.Helper()
			for name, do := range sumCalls(ctx, dev, 2) {
				go func() { h, _ := d.next(); d.send(answerTo(h), answer) }()
				got, err := do()
				if got != nil {
					t.Errorf("%s: %v", name, got)
				}
				want(t, err, targets...)
			}
		}
		answers(counted(0, 0, 0, 0), ErrInvalidAnswer, ErrOutcomeUnknown) // one result for two items
		answers(ok(1), ErrInvalidAnswer, ErrOutcomeUnknown)               // no length
		answers([]byte{1, 7, 0, 0, 0, 0, 0, 0}, adscodec.CodeServiceNotSupported)
		if s := c.Stats(); s.Malformed != 10 || c.Err() != nil {
			t.Errorf("%+v, %v", s, c.Err())
		}
	})
}

// SumReadAll sends the items in as few commands as the limits allow, in order.
func TestSumReadAll(t *testing.T) {
	const frame = 100
	run(t, []Option{WithLimits(Limits{SumItems: 5, FrameData: frame})}, func(t *testing.T, c *Client, d *device) {
		dev, ctx := c.Device(plcAddr), t.Context()
		lengths := func(n ...uint32) (items []adscodec.ReadRequest) {
			for i, l := range n {
				items = append(items, adscodec.ReadRequest{Group: 1, Offset: uint32(i), Length: l})
			}
			return items
		}
		for name, s := range map[string]struct {
			items []adscodec.ReadRequest
			want  []uint32 // items of each command
		}{
			"none":               {nil, nil},
			"one command":        {lengths(1, 1, 1, 1, 1), []uint32{5}},
			"too many items":     {lengths(1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1), []uint32{5, 5, 1}},
			"long answers":       {lengths(40, 44, 40, 45, 88), []uint32{2, 1, 1, 1}},
			"the longest answer": {lengths(frame-12, 0), []uint32{1, 1}},
		} {
			go func() {
				for _, n := range s.want {
					h, b := d.next()
					r, err := adscodec.ParseReadWriteRequest(b)
					if err != nil || r.Group != adscodec.GroupSumRead || r.Offset != n {
						t.Errorf("%s: %+v, %v; want %d items", name, r, err, n)
						return
					}
					reads, _ := adscodec.ParseSumReadRequest(r.Data, n)
					answer := make([]byte, 4*n)
					for _, i := range reads {
						answer = append(answer, bytes.Repeat([]byte{byte(i.Offset)}, int(i.Length))...)
					}
					d.send(answerTo(h), counted(answer...))
				}
			}()
			got, err := dev.SumReadAll(ctx, s.items)
			if err != nil || len(got) != len(s.items) {
				t.Errorf("%s: %d results, %v", name, len(got), err)
			}
			for i, r := range got {
				if want := bytes.Repeat([]byte{byte(i)}, int(s.items[i].Length)); r.Err() != nil || !bytes.Equal(r.Data, want) {
					t.Errorf("%s, item %d: %v", name, i, r)
				}
			}
		}
		synctest.Wait() // the writer counts a request behind its answer
		sent := c.Stats().Requests
		_, err := dev.SumReadAll(ctx, lengths(1, frame-11))
		if !errors.Is(err, ErrLimit) || !errors.Is(err, ErrNotSent) || c.Stats().Requests != sent {
			t.Error(err)
		}
		go func() {
			h, _ := d.next()
			d.send(answerTo(h), counted(make([]byte, 5*5)...))
			h, _ = d.next()
			d.send(answerTo(h), codeOnly(adscodec.CodeBusy))
		}()
		if got, err := dev.SumReadAll(ctx, lengths(1, 1, 1, 1, 1, 1)); got != nil || !errors.Is(err, adscodec.CodeBusy) {
			t.Error(got, err)
		}
	})
}

// TestSumWriteAll has a device that answers some of the commands. want are the errors of the
// items, and nothing may be sent after the command that ended it.
func TestSumWriteAll(t *testing.T) {
	const ok, access, changed = adscodec.CodeOK, adscodec.CodeInvalidAccess, adscodec.CodeSymbolVersionInvalid
	items := make([]adscodec.WriteRequest, 5)
	for i := range items {
		items[i] = adscodec.WriteRequest{Group: 1, Offset: uint32(i), Data: []byte{byte(i)}}
	}
	type answers [][]adscodec.ReturnCode // of the items of each command; one code for the command when there is one; none: no answer
	for name, s := range map[string]struct {
		items   int
		answers answers
		results int
		want    []error // nil: no ItemsError
		all     error   // for all
	}{
		"nothing":            {0, nil, 0, nil, nil},
		"three commands":     {5, answers{{ok, access}, {ok, ok}, {ok, ok}}, 5, nil, nil},
		"the last changed":   {3, answers{{ok, ok}, {changed, changed}}, 3, nil, nil},
		"changed":            {5, answers{{ok, changed}}, 2, []error{nil, changed, ErrSkipped, ErrSkipped, ErrSkipped}, nil},
		"refused as a whole": {5, answers{{ok, access}, {adscodec.CodeBusy}}, 2, []error{nil, access, adscodec.CodeBusy, adscodec.CodeBusy, ErrSkipped}, nil},
		"no answer":          {5, answers{{ok, ok}, {}}, 2, []error{nil, nil, ErrOutcomeUnknown, ErrOutcomeUnknown, ErrSkipped}, nil},
		"a router's no":      {5, answers{{adscodec.CodeDeviceTimeout}}, 0, []error{ErrOutcomeUnknown, ErrOutcomeUnknown, ErrSkipped, ErrSkipped, ErrSkipped}, nil},
		"one command":        {2, answers{{}}, 0, nil, ErrOutcomeUnknown},
	} {
		run(t, []Option{WithLimits(Limits{SumItems: 2})}, func(t *testing.T, c *Client, d *device) {
			served := make(chan struct{})
			go func() {
				defer close(served)
				for at := 0; len(s.answers) > 0; s.answers = s.answers[1:] {
					h, b := d.next()
					n := min(2, s.items-at)
					r, err := adscodec.ParseReadWriteRequest(b)
					if err != nil || r.Group != adscodec.GroupSumWrite || r.Offset != uint32(n) {
						t.Errorf("%s: %+v, %v", name, r, err)
						return
					}
					sent, err := adscodec.ParseSumWriteRequest(r.Data, uint32(n))
					if err != nil || sent[0].Offset != uint32(at) {
						t.Errorf("%s: %+v, %v", name, sent, err)
					}
					at += n
					switch codes := s.answers[0]; {
					case len(codes) == 1 && n == 2:
						d.send(answerTo(h), codeOnly(codes[0]))
					case len(codes) > 0:
						var b []byte
						for _, c := range codes[:n] {
							b = binary.LittleEndian.AppendUint32(b, uint32(c))
						}
						d.send(answerTo(h), counted(b...))
					}
				}
			}()
			got, err := c.Device(plcAddr).SumWriteAll(t.Context(), items[:s.items])
			<-served
			synctest.Wait()
			if len(got) != s.results {
				t.Errorf("%s: %d results, want %d", name, len(got), s.results)
			}
			some, isItems := errors.AsType[*ItemsError](err)
			switch {
			case s.want == nil:
				if isItems || !errors.Is(err, s.all) {
					t.Errorf("%s: %v", name, err)
				}
			case !isItems || len(some.Errors) != len(s.want):
				t.Errorf("%s: %v", name, err)
			default:
				for i, e := range some.Errors {
					if !errors.Is(e, s.want[i]) || errors.Is(e, ErrSkipped) && errors.Is(e, ErrOutcomeUnknown) {
						t.Errorf("%s, item %d: %v, want %v", name, i, e, s.want[i])
					}
				}
			}
		})
	}
}

func TestSumWriteAllLimits(t *testing.T) {
	run(t, []Option{WithLimits(Limits{FrameData: 100})}, func(t *testing.T, c *Client, d *device) {
		dev := c.Device(plcAddr)
		_, err := dev.SumWriteAll(t.Context(), []adscodec.WriteRequest{{Data: make([]byte, 72)}, {Data: make([]byte, 73)}})
		if !errors.Is(err, ErrLimit) || !errors.Is(err, ErrNotSent) || !strings.Contains(err.Error(), "item 1") || c.Stats().Requests != 0 {
			t.Error(err)
		}
		_ = c.Close()
		_, err = dev.SumWriteAll(t.Context(), make([]adscodec.WriteRequest, 20))
		if _, items := errors.AsType[*ItemsError](err); items || !errors.Is(err, ErrNotSent) {
			t.Error(err)
		}
	})
}

// TestSumWriteAllSingle sends each item alone; the third gets no answer.
func TestSumWriteAllSingle(t *testing.T) {
	run(t, []Option{WithLimits(Limits{SumItems: 2}), WithSingleRequests()}, func(t *testing.T, c *Client, d *device) {
		go func() {
			for _, code := range []adscodec.ReturnCode{0, adscodec.CodeInvalidAccess} {
				h, _ := d.next()
				d.send(answerTo(h), codeOnly(code))
			}
			d.next()
		}()
		got, err := c.Device(plcAddr).SumWriteAll(t.Context(), make([]adscodec.WriteRequest, 5))
		some, ok := errors.AsType[*ItemsError](err)
		if !ok || len(got) != 2 {
			t.Fatal(got, err)
		}
		for i, want := range []error{nil, adscodec.CodeInvalidAccess, ErrOutcomeUnknown, ErrSkipped, ErrSkipped} {
			if !errors.Is(some.Errors[i], want) {
				t.Errorf("item %d: %v, want %v", i, some.Errors[i], want)
			}
		}
	})
}
