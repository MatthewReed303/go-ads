// SPDX-License-Identifier: MIT

package client

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/events"
	"github.com/otfabric/go-ads/internal/handshake"
	"github.com/otfabric/go-ads/internal/transport"
	"github.com/otfabric/go-ads/secure"
)

// DefaultPort is the TCP port of an AMS router.
const DefaultPort = "48898"

// DefaultSecurePort is the TCP port of an AMS router for Secure ADS.
const DefaultSecurePort = "8016"

const defaultAMSPort = 33000

// Client is one connection to an AMS router. Its methods may be called from
// any goroutine, notification handlers included, except [Client.Wait].
//
// A Client does not reconnect. When the connection ends, [Client.Disconnected]
// is closed, and requests, handles and subscriptions end with an error; dial
// again and set them up anew.
type Client struct {
	// A valid answer to a request came, on time or late: the router works and has a
	// route to this client.
	answered atomic.Bool
	once     sync.Once
	sent     chan struct{} // closed when the first request is on the connection as a whole
	conn     transport.Conn
	within   context.Context // of Shutdown: until then the connection may take to close
	cfg      config
	local    ams.Addr
	remote   string
	router   *secure.Connection // nil without TLS

	// With WithRegistration: the port is given back at the end, unless the connection
	// is broken.
	registered *transport.TCP
	broken     atomic.Bool
	closing    atomic.Bool // the Close of the connection goes on by itself
	hangUp     *time.Timer // closes the connection when the router does not answer; set before dead is closed
	returned   atomic.Bool // the router has confirmed that it has the port again

	out  chan *call    // to the writer
	dead chan struct{} // closed when the connection ended
	done chan struct{} // closed when every goroutine ended
	wg   sync.WaitGroup

	programs sync.Map      // of ams.Addr: *programState
	heard    atomic.Uint64 // frames that came

	mu       sync.Mutex
	err      error // set when dead is closed
	running  int   // goroutines, handlers included
	nextID   uint32
	pending  map[uint32]*call
	subs     map[subKey]*Subscription
	subCount int           // subs and those being added
	changing int           // subscriptions being added at the device or removed from it
	quiet    chan struct{} // closed when changing gets 0; made by Shutdown
	ending   bool          // Shutdown began: no new subscriptions
	kept     error         // the first reason why a device may have kept a subscription
	handles  int
	late     map[uint32]expected // requests given up while nothing is answered yet

	pruning *pruning // with [WithPruning]
	early   early

	generations map[ams.NetID]uint64 // of the devices that restarted

	memory atomic.Int64
	log    *events.Queue[record]
	logMu  sync.Mutex
	limit  events.Limiter[string]
	stats  counters
}

// call is a request on its way.
type call struct {
	target    ams.Addr
	cmd       uint16
	id        uint32
	frame     []byte
	maxAnswer uint32
	reserved  int64       // of the memory limit
	of        generation  // of the device, when it is on its way
	started   atomic.Bool // the writer has claimed it, and may have sent some of it
	// confirm is called by the reader with the data of the answer, before it reads the
	// next frame: that may have the first sample of a new subscription. Or it is nil.
	confirm func(*call, []byte) error
	oneWay  bool        // it has no answer: the result is that it was sent
	prune   *subKey     // of a notification to delete that nobody here has
	result  chan result // gets exactly one, unless the caller gave up

	// Under the mutex of the client. The memory is free when the call is not
	// pending and neither goroutine uses its buffers.
	writing, reading, freed bool
}

// expected is what an answer to a request has to match.
type expected struct {
	target    ams.Addr
	cmd       uint16
	maxAnswer uint32
}

type result struct {
	data []byte // after the return code
	err  error
}

// Dial connects to the AMS router at address, a host with an optional port, or a Unix
// socket such as "unix:/run/ams/tcsyssrv.ams.sock". ctx limits connecting only.
//
// It does not check that the router accepts the client: ADS has no handshake.
// Use [Device.State] for that. With [WithTLS] there is one: each side has verified
// the other when Dial returns.
func Dial(ctx context.Context, address string, opts ...Option) (*Client, error) {
	cfg, err := configure(opts)
	if err != nil {
		return nil, err
	}
	if path, ok := strings.CutPrefix(address, "unix:"); ok {
		if cfg.tls != nil {
			return nil, errors.New("ads: there is no Secure ADS on a Unix socket")
		}
		conn, err := cfg.dial(ctx, "unix", path)
		if err != nil {
			return nil, fmt.Errorf("ads: connect: %w", err)
		}
		return plain(ctx, conn, address, cfg)
	}
	port := DefaultPort
	if cfg.tls != nil {
		port = DefaultSecurePort
	}
	address, host := withPort(address, port)
	var secured *handshake.Client
	if cfg.tls != nil {
		if secured, err = handshake.NewClient(*cfg.tls, host); err != nil {
			return nil, err
		}
	}
	conn, err := cfg.dial(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("ads: connect: %w", err)
	}
	if secured == nil {
		return plain(ctx, conn, address, cfg)
	}
	local, err := cfg.from(conn)
	if err != nil {
		return nil, err
	}
	protected, about, err := secured.Connect(ctx, conn, cfg.ioTimeout, local.NetID)
	if err != nil {
		return nil, fmt.Errorf("ads: connect to %s: %w", address, err)
	}
	cfg.transport = "TLS over " + conn.RemoteAddr().Network()
	c := start(transport.NewBare(protected, cfg.limits.frame(), cfg.ioTimeout), *local, address, cfg)
	c.router = &about
	return c, nil
}

func configure(opts []Option) (config, error) {
	cfg := config{timeout: defaultTimeout, ioTimeout: 10 * time.Second}
	for _, o := range opts {
		o(&cfg)
	}
	var err error
	if cfg.limits, err = cfg.limits.withDefaults(); err != nil {
		return cfg, err
	}
	if cfg.timeout <= 0 || cfg.ioTimeout <= 0 {
		return cfg, errors.New("ads: a timeout is not positive")
	}
	if cfg.register != nil && (cfg.local != nil || cfg.tls != nil) {
		return cfg, errors.New("ads: WithRegistration goes with neither WithLocalAddr nor WithTLS")
	}
	if cfg.dial == nil {
		cfg.dial = new(net.Dialer).DialContext
	}
	return cfg, nil
}

// withPort adds a port to an address that has none, and returns the host too.
func withPort(address, port string) (full, host string) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = strings.Trim(address, "[]")
		return net.JoinHostPort(host, port), host
	}
	return address, host
}

// plain starts a client without TLS.
func plain(ctx context.Context, conn net.Conn, address string, cfg config) (*Client, error) {
	cfg.transport = conn.RemoteAddr().Network()
	if cfg.register != nil {
		t, local, err := transport.Register(ctx, conn, *cfg.register, cfg.limits.frame(), cfg.ioTimeout)
		if err != nil {
			return nil, fmt.Errorf("ads: connect to %s: %w", address, err)
		}
		return start(t, local, address, cfg), nil
	}
	local, err := cfg.from(conn)
	if err != nil {
		return nil, err
	}
	return start(transport.NewTCP(conn, cfg.limits.frame(), cfg.ioTimeout), *local, address, cfg), nil
}

// from returns the address of the client on a connection, which it closes when there
// is none.
func (cfg config) from(conn net.Conn) (*ams.Addr, error) {
	if cfg.local != nil {
		return cfg.local, nil
	}
	if a := localFrom(conn.LocalAddr()); a != nil {
		return a, nil
	}
	_ = conn.Close()
	return nil, errors.New("ads: the local address is not IPv4: set WithLocalAddr, or WithRegistration on the machine of the router")
}

// Secure says what is known about the router at the other end, with [WithTLS].
// Without it, ok is false. The router is not the device: see [secure.Connection].
func (c *Client) Secure() (about secure.Connection, ok bool) {
	if c.router == nil {
		return about, false
	}
	return *c.router, true
}

func localFrom(a net.Addr) *ams.Addr {
	tcp, ok := a.(*net.TCPAddr)
	if !ok || tcp.IP.To4() == nil {
		return nil
	}
	ip := tcp.IP.To4()
	return &ams.Addr{NetID: ams.NetID{ip[0], ip[1], ip[2], ip[3], 1, 1}, Port: defaultAMSPort}
}

func start(conn transport.Conn, local ams.Addr, remote string, cfg config) *Client {
	c := &Client{
		conn: conn, cfg: cfg, local: local, remote: remote,
		out: make(chan *call), dead: make(chan struct{}), done: make(chan struct{}), sent: make(chan struct{}),
		pending: map[uint32]*call{}, subs: map[subKey]*Subscription{},
	}
	if cfg.register != nil {
		c.registered = conn.(*transport.TCP)
		c.registered.OnControl(c.control)
	}
	if cfg.recorder != nil {
		c.conn = &recorded{Conn: conn, tap: cfg.recorder.Connection(cfg.transport)}
	}
	c.running = 2
	if cfg.pruning {
		c.pruning = newPruning()
		c.running++
		c.wg.Add(1)
		go c.prune()
	}
	if cfg.logger != nil {
		c.running++
		c.log = events.New(64, func(r record) { r.write(cfg.logger) }, c.goroutineEnded)
	}
	c.wg.Add(2)
	go c.read()
	go c.write()
	c.logEvent(slog.LevelInfo, "connected", "")
	return c
}

// LocalAddr returns the AMS address of the client. With [WithRegistration] the router
// gave it, and its NetID is that of the router.
func (c *Client) LocalAddr() ams.Addr { return c.local }

// Close ends the connection. Operations in progress fail with [ErrClosed], and
// subscriptions end here. Nothing is sent to the device, and some devices keep
// the subscriptions of a closed connection: call [Subscription.Unsubscribe] first.
// With [WithRegistration] it gives the port back, for which it waits a second at most.
// It does not wait for notification handlers or the
// logger, so that a handler may call it; [Client.Done] and [Client.Wait] do.
//
// Close tells the device nothing about the subscriptions, and a device can keep
// them after the connection ended. [Client.Shutdown] removes them first.
//
// Close is safe to call more than once and from multiple goroutines.
func (c *Client) Close() error {
	c.fail(ErrClosed)
	c.wg.Wait()
	return nil
}

// Disconnected returns a channel that is closed when the connection ended, by
// Close or otherwise.
func (c *Client) Disconnected() <-chan struct{} { return c.dead }

// Err returns why the connection ended: [ErrClosed] after Close, an error that
// matches [ErrConnectionLost] otherwise, and nil while it is open.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Done returns a channel that is closed when the connection ended and the last
// notification handler and logger call returned.
func (c *Client) Done() <-chan struct{} { return c.done }

// Wait waits for [Client.Done] or the end of ctx. A notification handler must
// not call it: it would wait for itself.
func (c *Client) Wait(ctx context.Context) error { return wait(ctx, c.done) }

func wait(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return contextError(ctx)
	}
}

// fail ends the connection once, for the reason err.
func (c *Client) fail(err error) {
	calls, subs, within, giveBack, first := c.end(err)
	if !first {
		return
	}
	if !giveBack {
		c.closeConn(within)
	}
	for _, call := range calls {
		call.result <- result{err: call.failed(err)}
	}
	for _, s := range subs {
		s.end(err)
	}
	c.logEvent(slog.LevelInfo, "disconnected", err.Error())
	c.log.Stop()
}

// closeConn closes the connection, and keeps whether that goes on after ctx.
func (c *Client) closeConn(ctx context.Context) {
	if err := transport.CloseContext(ctx, c.conn); errors.Is(err, transport.ErrClosing) {
		c.closing.Store(true)
	}
}

// end notes the end of the connection, and takes what waited for it. first is false when
// it had ended before.
func (c *Client) end(err error) (calls map[uint32]*call, subs map[subKey]*Subscription, within context.Context, giveBack, first bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return nil, nil, nil, false, false
	}
	c.err = err
	if len(c.subs)+c.changing > 0 {
		c.kept = cmp.Or(c.kept, fmt.Errorf("the connection ended before they were removed: %w", err))
	}
	calls, subs, within = c.pending, c.subs, c.within
	c.pending, c.subs = map[uint32]*call{}, map[subKey]*Subscription{}
	giveBack = c.registered != nil && !c.broken.Load()
	if giveBack { // write does it, and read ends when the answer is there
		c.hangUp = time.AfterFunc(transport.GiveBack, func() { c.closeConn(within) })
	}
	close(c.dead)
	for _, call := range calls {
		c.free(call)
	}
	return calls, subs, within, giveBack, true
}

// failed adds to err whether the device may have the request.
func (r *call) failed(err error) error {
	if r.started.Load() {
		return fmt.Errorf("%w: %w", ErrOutcomeUnknown, err)
	}
	return fmt.Errorf("%w: %w", ErrNotSent, err)
}

// startLocked counts a goroutine. The caller holds the mutex and has seen that
// the connection is open. library is one that Close waits for.
func (c *Client) startLocked(library bool, fn func()) {
	c.running++
	if library {
		c.wg.Add(1)
	}
	go func() {
		if library {
			defer c.wg.Done()
		}
		defer c.goroutineEnded()
		fn()
	}()
}

func (c *Client) goroutineEnded() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running--; c.running == 0 && c.err != nil {
		close(c.done)
	}
}

// reserve takes n bytes of the memory limit.
func (c *Client) reserve(n int64) bool {
	if c.memory.Add(n) > int64(c.cfg.limits.Memory) {
		c.memory.Add(-n)
		return false
	}
	return true
}

// payload is the data of a request: its size, and a function that appends it.
// It is encoded into the frame when the memory for that is reserved.
type payload struct {
	size   int
	append func([]byte) ([]byte, error)
}

func raw(data []byte) payload {
	return payload{len(data), func(b []byte) ([]byte, error) { return append(b, data...), nil }}
}

// patient is the key of a context whose requests wait for their answer as long as the
// connection and the context last, and not for the request timeout: see
// [SessionSubscription.again].
type patient struct{}

// request sends one request and waits for its answer, whose data after the
// return code has at most maxAnswer bytes.
func (c *Client) request(ctx context.Context, target ams.Addr, cmd uint16, data payload, maxAnswer uint32, confirm func(*call, []byte) error) ([]byte, error) {
	return c.exchange(ctx, &call{target: target, cmd: cmd, confirm: confirm}, data, maxAnswer)
}

// tell sends a message that has no answer, and returns when the connection took it.
func (c *Client) tell(ctx context.Context, target ams.Addr, cmd uint16, data []byte) error {
	_, err := c.exchange(ctx, &call{target: target, cmd: cmd, oneWay: true}, raw(data), 0)
	return err
}

// exchange sends r and waits for its answer, and counts how that ended.
func (c *Client) exchange(ctx context.Context, r *call, data payload, maxAnswer uint32) ([]byte, error) {
	start := time.Now()
	b, err := c.carry(ctx, r, data, maxAnswer)
	c.ended(start, r.oneWay, err)
	return b, err
}

func (c *Client) carry(ctx context.Context, r *call, data payload, maxAnswer uint32) ([]byte, error) {
	if ctx.Value(patient{}) == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.cfg.timeout)
		defer cancel()
	}
	notSent := func(err error) ([]byte, error) { return nil, fmt.Errorf("%w: %w", ErrNotSent, err) }
	if ctx.Err() != nil {
		return notSent(contextError(ctx))
	}
	limit := int64(c.cfg.limits.FrameData)
	if int64(data.size) > limit || int64(maxAnswer)+4 > limit {
		return notSent(fmt.Errorf("%w: %d bytes to send and %d to receive, a frame has %d", ErrLimit, data.size, maxAnswer, limit))
	}
	r.maxAnswer, r.reserved, r.result = maxAnswer+4, int64(maxAnswer)+4+ams.HeaderLen+int64(data.size), make(chan result, 1)
	if !c.reserve(r.reserved) {
		return notSent(fmt.Errorf("%w: memory", ErrLimit))
	}
	frame, err := data.append(make([]byte, ams.HeaderLen, ams.HeaderLen+data.size))
	if err == nil {
		err = c.register(ctx, r)
	}
	if err != nil {
		c.memory.Add(-r.reserved)
		return notSent(err)
	}
	h := ams.Header{Target: r.target, Source: c.local, Command: r.cmd, StateFlags: adscodec.FlagCommand, Length: uint32(data.size), InvokeID: r.id}
	h.Append(frame[:0])
	r.frame = frame

	select {
	case c.out <- r:
	case res := <-r.result: // the connection ended
		return res.data, res.err
	case <-ctx.Done():
		if c.forget(r) {
			return notSent(contextError(ctx))
		}
	}
	select {
	case res := <-r.result:
		return res.data, res.err
	case <-ctx.Done():
	}
	if c.giveUp(r) {
		return nil, r.failed(contextError(ctx))
	}
	res := <-r.result // it came at the same time
	return res.data, res.err
}

// register gives r an invoke ID. IDs count up, so that one is used again only
// after all others: a late answer cannot complete a newer request. A request for an
// earlier generation of the device is refused.
func (c *Client) register(ctx context.Context, r *call) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	if g, ok := generationOf(ctx, c, r.target.NetID); ok && g.overLocked() != nil {
		return ErrRestarted
	}
	r.of = generation{c, r.target.NetID, c.generations[r.target.NetID]}
	waiting := len(c.pending)
	if key, ok := ctx.Value(pruneRequest{}).(subKey); ok {
		r.prune, c.pruning.out = &key, 1
	} else if c.pruning != nil {
		waiting -= c.pruning.out // it takes no place of others
	}
	if r.prune == nil && waiting >= c.cfg.limits.Requests {
		return fmt.Errorf("%w: %d requests are waiting", ErrLimit, waiting)
	}
	for {
		c.nextID++
		if _, used := c.pending[c.nextID]; !used {
			break
		}
	}
	r.id = c.nextID
	c.pending[r.id] = r
	return nil
}

// claim gives r to the writer, unless its caller gave up. It and forget are
// atomic together: a request that ended with [ErrNotSent] is never sent, and
// one that may be sent ends with [ErrOutcomeUnknown].
func (c *Client) claim(r *call) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending[r.id] != r {
		return false
	}
	r.writing = true
	r.started.Store(true)
	return true
}

func (c *Client) written(r *call) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r.writing = false
	c.free(r)
}

// free gives back the memory of r when nothing uses it. c.mu is held.
func (c *Client) free(r *call) {
	if c.pending[r.id] == r || r.writing || r.reading || r.freed {
		return
	}
	r.freed = true
	c.memory.Add(-r.reserved)
}

// forget removes r and reports whether it was still waiting.
func (c *Client) forget(r *call) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.forgetLocked(r)
}

// giveUp is forget for a request that may have been sent. Until something is
// answered it keeps what a late answer has to match, for as many requests as can
// wait at a time. The first ones are kept: their answers come first.
func (c *Client) giveUp(r *call) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.forgetLocked(r) {
		return false
	}
	if !r.oneWay && !c.answered.Load() && len(c.late) < c.cfg.limits.Requests {
		if c.late == nil {
			c.late = map[uint32]expected{}
		}
		c.late[r.id] = expected{r.target, r.cmd, r.maxAnswer}
	}
	return true
}

func (c *Client) forgetLocked(r *call) bool {
	if c.pending[r.id] != r {
		return false
	}
	delete(c.pending, r.id)
	c.free(r)
	return true
}

func (c *Client) write() {
	defer c.wg.Done()
	defer c.goroutineEnded()
	for {
		select {
		case r := <-c.out:
			if err := c.transmit(r); err != nil {
				c.lose(err)
				return
			}
		case <-c.dead:
			if c.hangUp != nil && c.registered.WriteControl(transport.KindPortClose, transport.Port(c.local.Port)) != nil {
				_ = c.conn.Close()
			}
			return
		}
	}
}

// transmit sends r, unless its caller gave up before.
func (c *Client) transmit(r *call) error {
	if r.prune != nil && !c.pruneAllowed(r) {
		if c.forget(r) {
			r.result <- result{err: fmt.Errorf("%w: %w", ErrNotSent, errPruneLater)}
		}
		return nil
	}
	if !c.claim(r) {
		return nil
	}
	defer c.written(r)
	// Counted before it leaves: its answer can come before Write has returned.
	c.add(nRequests, 1)
	n, err := c.conn.Write(r.frame)
	if err != nil {
		if n == 0 {
			c.add(nRequests, ^uint64(0)) // nothing of it has left
		}
		r.started.Store(n > 0)
		return err
	}
	if r.oneWay { // an answer to it is not expected, and tells nothing
		if c.forget(r) {
			r.result <- result{}
		}
		return nil
	}
	c.once.Do(func() { close(c.sent) })
	return nil
}

func (c *Client) read() {
	defer c.wg.Done()
	defer c.goroutineEnded()
	for {
		h, err := c.conn.Next()
		if err == nil {
			err = c.frame(h)
		}
		if err != nil {
			if errors.Is(err, transport.ErrFraming) {
				c.count(nMalformed, "malformed", err)
			}
			c.lose(err)
			return
		}
	}
}

// lose ends a connection that cannot be used any more.
func (c *Client) lose(err error) {
	c.broken.Store(true)
	c.fail(fmt.Errorf("%w: %w", ErrConnectionLost, err))
	_ = c.conn.Close() // when it has ended already, and waits for the port
	if c.hangUp != nil {
		c.hangUp.Stop()
	}
}

var errGivenBack = errors.New("the router has the port again")

// control handles a frame of the router that is not an AMS command.
func (c *Client) control(kind uint16, data []byte) error {
	switch kind {
	case transport.KindPortClose:
		c.returned.Store(true)
		return errGivenBack
	case transport.KindRouterNote:
		return transport.ParseNote(data)
	}
	return fmt.Errorf("%w: frame %#x of the router", transport.ErrFraming, kind)
}

// frame handles one frame. An error ends the connection.
func (c *Client) frame(h ams.Header) error {
	c.heard.Add(1)
	switch {
	case c.registered != nil && c.Err() != nil: // it has ended, and waits for the port
		return nil
	case h.Target != c.local || h.StateFlags&adscodec.FlagCommand == 0:
		c.count(nUnmatched, "unmatched", errors.New("frame for another address"))
		return nil
	case h.StateFlags&adscodec.FlagResponse != 0:
		return c.answer(h)
	case h.Command != adscodec.CmdNotification:
		c.count(nUnmatched, "unmatched", errors.New("request sent to a client"))
		return nil
	}
	c.add(nNotifications, 1)
	if !c.reserve(int64(h.Length)) {
		c.loseFrame(h.Source)
		return nil
	}
	defer c.memory.Add(-int64(h.Length))
	body, err := c.conn.Body()
	if err != nil {
		return err
	}
	n, err := adscodec.ParseNotification(body, c.cfg.compatible&DotNetNotificationLength != 0)
	if err != nil {
		var wrong *adscodec.NotificationLengthError
		if errors.As(err, &wrong) && wrong.Short() {
			err = fmt.Errorf("%w: see WithCompatibility(DotNetNotificationLength)", err)
		}
		c.count(nMalformed, "malformed", err)
		return nil
	}
	if n.Length == adscodec.LengthShort {
		c.add(nCompatibility, 1)
	}
	for s := range n.Samples() {
		if sub := c.subscription(h.Source, s.Handle, &s); sub != nil {
			sub.push(s)
		}
	}
	return nil
}

// subscription returns who gets the samples with this number, or nil. s is one of them that
// can be kept.
func (c *Client) subscription(source ams.Addr, handle uint32, s *adscodec.Sample) *Subscription {
	sub, kept := c.taker(subKey{source, handle}, s)
	if sub == nil && !kept {
		c.count(nUnmatched, "unmatched", errors.New("sample for an unknown notification handle"))
	}
	return sub
}

// taker returns the subscription of key. Without one, the sample is kept for a
// subscription that is being made, or the notification is noted to be deleted.
func (c *Client) taker(key subKey, s *adscodec.Sample) (sub *Subscription, kept bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	sub = c.subs[key]
	if sub == nil && s != nil && c.keepLocked(key, *s) {
		return nil, true
	}
	if sub == nil && c.pruning != nil {
		c.pruneLocked(key)
	}
	return sub, false
}

// loseFrame reads over a notification that the memory limit has no room for.
// It keeps nothing but counts each sample as lost for its subscription. What it
// cannot read is left to the next frame, which finds a broken connection too.
func (c *Client) loseFrame(source ams.Addr) {
	var b [12]byte
	le := binary.LittleEndian
	next := func(n int) bool { _, err := io.ReadFull(c.conn, b[:n]); return err == nil }
	if !next(8) {
		return
	}
	for stamps := le.Uint32(b[4:]); stamps > 0 && next(12); stamps-- {
		for count := le.Uint32(b[8:]); count > 0 && next(8); count-- {
			handle, size := le.Uint32(b[:]), int64(le.Uint32(b[4:]))
			if n, _ := io.CopyN(io.Discard, c.conn, size); n < size {
				return
			}
			if sub := c.subscription(source, handle, nil); sub != nil {
				sub.lost1()
			}
		}
	}
}

// waiting returns the request that h answers, which the reader has from then on, or nil.
func (c *Client) waiting(h ams.Header) *call {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.pending[h.InvokeID]
	if r == nil || r.oneWay || r.cmd != h.Command || r.target != h.Source || !r.started.Load() {
		return nil
	}
	r.reading = true
	return r
}

func (c *Client) answer(h ams.Header) error {
	r := c.waiting(h)
	if r == nil {
		c.count(nUnmatched, "unmatched", errors.New("answer without a request"))
		return c.lateAnswer(h)
	}
	defer c.wasRead(r)
	var res result
	valid := true // an error is a valid answer too
	switch {
	case h.ErrorCode != 0: // the router or the device refused the frame itself
		res.err = adscodec.ReturnCode(h.ErrorCode)
	case h.Length > r.maxAnswer:
		res.err = r.invalid(fmt.Errorf("%d bytes, at most %d were asked for", h.Length, r.maxAnswer))
	default:
		body, err := c.conn.Body()
		if err != nil {
			return err
		}
		code, rest, err := adscodec.SplitResult(body)
		switch {
		case err != nil:
			res.err = r.invalid(err)
		case code != adscodec.CodeOK:
			res.err = code
		default:
			res.data = rest
			valid = complete(r.cmd, rest, uint64(len(rest)))
		}
	}
	valid = valid && !errors.Is(res.err, ErrInvalidAnswer)
	if !c.forget(r) {
		if valid {
			c.works()
		}
		c.count(nUnmatched, "unmatched", errors.New("answer after its request ended"))
		return nil
	}
	if r.confirm != nil && res.err == nil {
		res.err = r.confirm(r, res.data)
	}
	if errors.Is(res.err, ErrInvalidAnswer) {
		c.count(nMalformed, "malformed", res.err)
	} else if valid { // else the caller finds out, and counts it
		c.works()
	}
	c.add(nAnswers, 1)
	c.wasRead(r) // before the caller goes on
	r.result <- res
	return nil
}

// lateAnswer looks whether a frame that nobody waits for is a valid answer to a
// request that was given up. It keeps nothing of it.
func (c *Client) lateAnswer(h ams.Header) error {
	want, ok := c.givenUp(h.InvokeID)
	if !ok || want.cmd != h.Command || want.target != h.Source {
		return nil
	}
	if h.ErrorCode == 0 {
		if h.Length < 4 || h.Length > want.maxAnswer {
			return nil
		}
		var b [8]byte // the return code, and the length of a counted answer
		head := b[:min(h.Length, 8)]
		if _, err := io.ReadFull(c.conn, head); err != nil {
			return err
		}
		if _, err := io.CopyN(io.Discard, c.conn, int64(h.Length)-int64(len(head))); err != nil {
			return err
		}
		if code := binary.LittleEndian.Uint32(head); code == 0 && !complete(h.Command, head[4:], uint64(h.Length-4)) {
			return nil
		}
	}
	c.works()
	return nil
}

// complete reports whether the answer to a command that succeeded has the size that
// Beckhoff specifies for it. size is that of the data after the return code, and b
// its beginning, at least 4 bytes if it has them.
func complete(cmd uint16, b []byte, size uint64) bool {
	switch cmd {
	case adscodec.CmdReadDeviceInfo: // version, build and name
		return size == 20
	case adscodec.CmdReadState, adscodec.CmdAddNotification: // two states; a handle
		return size == 4
	case adscodec.CmdRead, adscodec.CmdReadWrite: // a length, and as many bytes
		return size >= 4 && uint64(binary.LittleEndian.Uint32(b)) == size-4
	default: // the return code is all
		return size == 0
	}
}

// givenUp returns what is known of a request that was given up.
func (c *Client) givenUp(id uint32) (expected, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	want, ok := c.late[id]
	return want, ok
}

// works notes that a valid answer came.
func (c *Client) works() {
	if !c.answered.Swap(true) {
		c.forgetLate()
	}
}

func (c *Client) forgetLate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.late = nil
}

// wasRead ends the use of r by the reader. The device has the request, or it
// would not have answered, so the writer is done with it too.
func (c *Client) wasRead(r *call) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r.reading, r.writing = false, false
	c.free(r)
}

func (r *call) invalid(err error) error { return r.failed(fmt.Errorf("%w: %w", ErrInvalidAnswer, err)) }
