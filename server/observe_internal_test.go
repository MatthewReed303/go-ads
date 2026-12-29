// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/transport"
	"github.com/otfabric/go-ads/secure"
)

// Every way in which a connection ends or is refused has a cause of its own.
func TestCauseOf(t *testing.T) {
	for want, err := range map[Cause]error{
		CauseNone:          nil,
		CauseClosed:        fmt.Errorf("x: %w", ErrClosed),
		CauseFirstFrame:    errFirstFrame,
		CauseNoRoute:       errNoRoute,
		CauseRouteLimit:    errRouteLimit,
		CauseLogin:         fmt.Errorf("%w: %w", secure.ErrRefused, secure.RefusedLogin),
		CauseCertificate:   fmt.Errorf("%w: %w", secure.ErrRefused, secure.RefusedCertificate),
		CauseHandshake:     secure.ErrNoCommonTLS,
		CauseMalformed:     transport.ErrFraming,
		CauseTransport:     errors.New("reset"),
		CauseForeignSource: caused{CauseForeignSource, errors.New("x")},
	} {
		if got := causeOf(err); got != want {
			t.Errorf("%v: %v, want %v", err, got, want)
		}
	}
	if causeOf(fmt.Errorf("%w: %w", secure.ErrRefused, secure.RefusedName)) != CauseCertificate || causeOf(secure.ErrUntrusted) != CauseCertificate || causeOf(secure.ErrMalformed) != CauseHandshake {
		t.Error("the causes of a handshake")
	}
	if err := (caused{CauseNoRoute, errNoRoute}); err.Error() != errNoRoute.Error() || !errors.Is(err, errNoRoute) {
		t.Error(err)
	}
}

// After Close nothing of the application is started any more.
func TestNoCallsAfterClose(t *testing.T) {
	calls := 0
	s := newTest(t, WithAuthorizer(func(context.Context, AccessRequest) error { calls++; return nil }))
	l := &link{h: s.host, ctx: t.Context()}
	one := questions{asked: []AccessRequest{{}}}
	if r := l.rule(one, nil); r.code != adscodec.CodeOK || !r.asked {
		t.Fatal(r.code)
	}
	_ = s.Close()
	if r := l.rule(one, nil); r.code != adscodec.CodeAccessDenied || calls != 1 {
		t.Error(r.code, calls)
	}
	if s.goApplication(func() { calls++ }) {
		t.Error("it began")
	}
	<-s.Done()
	if st := s.Stats(); calls != 1 || st.Unauthorized != 1 || st.AuthorizerFailed != 1 || st.Authorizers != 0 {
		t.Errorf("%d calls, %+v", calls, st)
	}
}

// A device that left its router gives no handles to the connections that it had.
func TestHandleOfDeviceThatLeft(t *testing.T) {
	s := newTest(t)
	c := newConn(&link{h: s.host, frame: s.cfg.limits.FrameData, ctx: t.Context()}, s, ams.Addr{})
	c.handles = nil
	out, done := c.readWriteOwn(adscodec.ReadWriteRequest{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("x\x00")})
	if !done || out.code != adscodec.CodeNoMoreHandles || s.Stats().LimitsReached != 0 {
		t.Errorf("%+v, %t", out, done)
	}
}

// A request that cannot be read, and one that nothing can be asked about, is refused
// without a question, whatever it is for.
func TestRuleOfUnreadable(t *testing.T) {
	calls := 0
	s := newTest(t, WithAuthorizer(func(context.Context, AccessRequest) error { calls++; return nil }))
	l := &link{h: s.host, ctx: t.Context()}
	h := ams.Header{Target: ams.Addr{Port: 851}, Command: adscodec.CmdRead, InvokeID: 4}
	for want, err := range map[adscodec.ReturnCode]error{
		adscodec.CodeInvalidSize: adscodec.ErrMalformed, adscodec.CodeServiceNotSupported: errCommand, adscodec.CodeAccessDenied: errInside,
	} {
		if r := l.rule(questionsApart(h, nil, err, 3), nil); r.code != want || r.asked {
			t.Errorf("%v: %+v", err, r)
		}
	}
	if qs := questionsApart(h, nil, errSumItems, 3); qs.code != adscodec.CodeInvalidSize || qs.malformed {
		t.Errorf("%+v", qs)
	}
	if r := l.rule(questionsApart(h, nil, nil, 3), nil); r.code != adscodec.CodeInvalidSize {
		t.Errorf("nothing taken apart: %+v", r)
	}
	if r := l.rule(questions{}, nil); r.code != adscodec.CodeAccessDenied || r.asked || calls != 0 {
		t.Errorf("no question: %+v, %d calls", r, calls)
	}
}

// A panic on the goroutine that sends the samples ends its connection, and is counted.
func TestNotifierPanics(t *testing.T) {
	r, l, _ := testRouter(t)
	c := newConn(l, newTest(t), ams.Addr{})
	c.subs[1] = &subscription{conn: c, handle: 1, started: true, own: func() []byte { panic("a value") }}
	c.notify()
	if st := r.Stats(); st.Panics != 1 || l.ctx.Err() == nil {
		t.Errorf("%+v, %v", st, l.ctx.Err())
	}
}

// A sum whose items were not all decided has none that is carried out.
func TestVerdictOfUndecidedItems(t *testing.T) {
	s := newTest(t, WithAuthorizer(func(context.Context, AccessRequest) error { return nil }))
	c := newConn(&link{h: s.host, ctx: t.Context()}, s, ams.Addr{})
	ok, no := adscodec.CodeOK, adscodec.CodeAccessDenied
	if c.verdict(nil, 0, 2) != no || c.verdict([]adscodec.ReturnCode{ok}, 0, 2) != no || c.verdict([]adscodec.ReturnCode{ok, no}, 0, 2) != ok || c.verdict([]adscodec.ReturnCode{ok, no}, 1, 2) != no {
		t.Error("with an authorizer")
	}
	if c := newConn(&link{h: newTest(t).host, ctx: t.Context()}, s, ams.Addr{}); c.verdict(nil, 0, 2) != ok {
		t.Error("without one")
	}
}
