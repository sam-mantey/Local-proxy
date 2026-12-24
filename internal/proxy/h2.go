package proxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"lightproxy/internal/httpmsg"
	"lightproxy/internal/sender"
)

// HTTP/2 towards clients (RFC 9113).
//
// LightProxy terminates the client's HTTP/2 connection itself, using the
// x/net/http2 framer and HPACK codec directly rather than net/http's server:
// net/http hands headers over as a map, which loses their order and the
// pseudo-header placement. Each stream becomes one Exchange whose Request is
// the HTTP/2 textual form described in httpmsg/proto.go (start line
// "… HTTP/2"), so History, Inspector and Repeater see what the client sent.
// The upstream side is still HTTP/1.1; Request.ToHTTP1 builds that copy and
// Exchange.UpstreamProto records it.

const (
	h2ClientPreface = http2.ClientPreface // "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"
	h2PrefaceTail   = "SM\r\n\r\n"        // what follows "PRI * HTTP/2.0" + blank line
	h2MaxStreams    = 250
	h2StreamWindow  = 1 << 20  // receive window advertised per stream
	h2ConnWindow    = 16 << 20 // receive window for the whole connection
	h2DefaultWindow = 65535
	h2DefaultFrame  = 16384
	h2WriteTimeout  = 60 * time.Second
)

// isH2Preface reports whether an HTTP/1-parsed request is actually the start
// of the HTTP/2 connection preface (cleartext HTTP/2 with prior knowledge).
func isH2Preface(req *httpmsg.Request) bool {
	return req.Method == "PRI" && req.Target == "*" && req.Proto == "HTTP/2.0" && len(req.Headers) == 0
}

type h2Conn struct {
	p     *Proxy
	c     net.Conn
	fixed *sender.Target // CONNECT tunnel target; nil when spoken to the proxy port directly
	ctx   context.Context

	// wmu serialises frame writes and guards the HPACK encoder, whose
	// state must follow the order header blocks are written in.
	wmu  sync.Mutex
	fr   *http2.Framer
	henc *hpack.Encoder
	hbuf bytes.Buffer
	werr error

	peerMaxFrame atomic.Uint32

	// mu guards the fields below and the per-stream state; cond signals
	// changes to send windows and stream/connection state.
	mu          sync.Mutex
	cond        *sync.Cond
	streams     map[uint32]*h2Stream
	maxStreamID uint32
	connSendWin int64
	peerInitWin int64
	closed      bool
	goingAway   bool

	wg sync.WaitGroup
}

type h2Stream struct {
	id     uint32
	req    *httpmsg.Request
	body   bytes.Buffer
	ctx    context.Context
	cancel context.CancelFunc

	// Guarded by h2Conn.mu.
	sendWin    int64
	remoteDone bool // END_STREAM received
	reset      bool // RST_STREAM received
	tooLarge   bool
	dispatched bool
}

var errStreamGone = errors.New("http2: stream closed")

// serveH2 serves an HTTP/2 connection whose client preface has been read.
func (p *Proxy) serveH2(ctx context.Context, c net.Conn, r io.Reader, fixed *sender.Target) {
	ctx, cancel := context.WithCancel(ctx)
	cc := &h2Conn{
		p: p, c: c, fixed: fixed, ctx: ctx,
		streams: map[uint32]*h2Stream{}, connSendWin: h2DefaultWindow, peerInitWin: h2DefaultWindow,
	}
	cc.cond = sync.NewCond(&cc.mu)
	cc.peerMaxFrame.Store(h2DefaultFrame)
	cc.fr = http2.NewFramer(c, r)
	cc.fr.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	cc.fr.MaxHeaderListSize = httpmsg.MaxHeaderBytes
	cc.fr.SetMaxReadFrameSize(h2DefaultFrame)
	cc.henc = hpack.NewEncoder(&cc.hbuf)
	defer func() {
		cancel()
		cc.mu.Lock()
		cc.closed = true
		cc.cond.Broadcast()
		cc.mu.Unlock()
		c.Close() // unblocks handlers stuck writing to a client that stopped reading
		cc.wg.Wait()
	}()

	err := cc.write(func(fr *http2.Framer) error {
		if err := fr.WriteSettings(
			http2.Setting{ID: http2.SettingMaxConcurrentStreams, Val: h2MaxStreams},
			http2.Setting{ID: http2.SettingInitialWindowSize, Val: h2StreamWindow},
			http2.Setting{ID: http2.SettingMaxHeaderListSize, Val: httpmsg.MaxHeaderBytes},
		); err != nil {
			return err
		}
		return fr.WriteWindowUpdate(0, h2ConnWindow-h2DefaultWindow)
	})
	if err != nil {
		return
	}
	_ = c.SetReadDeadline(time.Now().Add(clientIdle))
	cc.readLoop()
}

// write runs f with exclusive use of the framer. A failed write leaves the
// connection unusable (a frame may be half written), so it is closed.
func (cc *h2Conn) write(f func(fr *http2.Framer) error) error {
	cc.wmu.Lock()
	defer cc.wmu.Unlock()
	if cc.werr != nil {
		return cc.werr
	}
	_ = cc.c.SetWriteDeadline(time.Now().Add(h2WriteTimeout))
	if err := f(cc.fr); err != nil {
		cc.werr = err
		cc.c.Close()
		return err
	}
	return nil
}

func (cc *h2Conn) goAway(code http2.ErrCode) {
	cc.mu.Lock()
	last := cc.maxStreamID
	cc.mu.Unlock()
	_ = cc.write(func(fr *http2.Framer) error { return fr.WriteGoAway(last, code, nil) })
}

func (cc *h2Conn) rst(id uint32, code http2.ErrCode) {
	_ = cc.write(func(fr *http2.Framer) error { return fr.WriteRSTStream(id, code) })
}

func (cc *h2Conn) readLoop() {
	for {
		f, err := cc.fr.ReadFrame()
		if err != nil {
			var se http2.StreamError
			if errors.As(err, &se) {
				// e.g. an invalid header field: fail that stream only.
				cc.mu.Lock()
				st := cc.streams[se.StreamID]
				if st == nil && se.StreamID > cc.maxStreamID && se.StreamID%2 == 1 {
					cc.maxStreamID = se.StreamID
				}
				cc.mu.Unlock()
				if st != nil {
					cc.markReset(st)
				}
				cc.rst(se.StreamID, se.Code)
				continue
			}
			var ce http2.ConnectionError
			if errors.As(err, &ce) {
				cc.goAway(http2.ErrCode(ce))
			} else if isClosedErr(err) {
				cc.goAway(http2.ErrCodeNo)
			} else {
				cc.p.cfg.Logger.Debug("proxy: HTTP/2 read", "err", err)
			}
			return
		}
		if code, ok := cc.handleFrame(f); !ok {
			cc.goAway(code)
			return
		}
	}
}

// handleFrame processes one frame; ok=false is a connection error.
func (cc *h2Conn) handleFrame(f http2.Frame) (code http2.ErrCode, ok bool) {
	switch f := f.(type) {
	case *http2.SettingsFrame:
		if f.IsAck() {
			return 0, true
		}
		err := f.ForeachSetting(func(s http2.Setting) error {
			// Out-of-range values (e.g. MAX_FRAME_SIZE 0, which would stall
			// every DATA write) are connection errors (RFC 9113 §6.5.2).
			if err := s.Valid(); err != nil {
				return err
			}
			switch s.ID {
			case http2.SettingInitialWindowSize:
				cc.mu.Lock()
				delta := int64(s.Val) - cc.peerInitWin
				cc.peerInitWin = int64(s.Val)
				for _, st := range cc.streams {
					st.sendWin += delta
				}
				cc.cond.Broadcast()
				cc.mu.Unlock()
			case http2.SettingMaxFrameSize:
				cc.peerMaxFrame.Store(s.Val)
			case http2.SettingHeaderTableSize:
				cc.wmu.Lock()
				cc.henc.SetMaxDynamicTableSizeLimit(s.Val)
				cc.wmu.Unlock()
			}
			return nil
		})
		if err != nil {
			var ce http2.ConnectionError
			if errors.As(err, &ce) {
				return http2.ErrCode(ce), false
			}
			return http2.ErrCodeProtocol, false
		}
		return 0, cc.write(func(fr *http2.Framer) error { return fr.WriteSettingsAck() }) == nil
	case *http2.PingFrame:
		if !f.IsAck() {
			data := f.Data
			return 0, cc.write(func(fr *http2.Framer) error { return fr.WritePing(true, data) }) == nil
		}
	case *http2.WindowUpdateFrame:
		cc.mu.Lock()
		if f.StreamID == 0 {
			cc.connSendWin += int64(f.Increment)
		} else if st := cc.streams[f.StreamID]; st != nil {
			st.sendWin += int64(f.Increment)
		}
		cc.cond.Broadcast()
		cc.mu.Unlock()
	case *http2.MetaHeadersFrame:
		return cc.onHeaders(f)
	case *http2.DataFrame:
		return cc.onData(f)
	case *http2.RSTStreamFrame:
		cc.mu.Lock()
		st := cc.streams[f.StreamID]
		cc.mu.Unlock()
		if st != nil {
			cc.markReset(st)
		}
	case *http2.GoAwayFrame:
		cc.mu.Lock()
		cc.goingAway = true
		cc.mu.Unlock()
	case *http2.PushPromiseFrame:
		return http2.ErrCodeProtocol, false // clients must not push
	}
	return 0, true
}

func (cc *h2Conn) markReset(st *h2Stream) {
	cc.mu.Lock()
	st.reset = true
	cc.cond.Broadcast()
	cc.mu.Unlock()
	st.cancel()
}

func (cc *h2Conn) onHeaders(f *http2.MetaHeadersFrame) (http2.ErrCode, bool) {
	id := f.StreamID
	cc.mu.Lock()
	if st := cc.streams[id]; st != nil {
		// Trailers end the request; LightProxy does not forward request
		// trailers (HTTP/1.1 upstream requests are not chunked).
		if st.remoteDone || !f.StreamEnded() {
			cc.mu.Unlock()
			return http2.ErrCodeProtocol, false
		}
		st.remoteDone = true
		cc.mu.Unlock()
		cc.dispatch(st)
		return 0, true
	}
	if id%2 == 0 || id <= cc.maxStreamID {
		cc.mu.Unlock()
		return http2.ErrCodeProtocol, false
	}
	cc.maxStreamID = id
	refuse := cc.goingAway || len(cc.streams) >= h2MaxStreams
	cc.mu.Unlock()
	if refuse {
		cc.rst(id, http2.ErrCodeRefusedStream)
		return 0, true
	}

	req, err := h2Request(f)
	ctx, cancel := context.WithCancel(cc.ctx)
	st := &h2Stream{id: id, req: req, ctx: ctx, cancel: cancel}
	cc.mu.Lock()
	st.sendWin = cc.peerInitWin
	cc.streams[id] = st
	if len(cc.streams) == 1 {
		_ = cc.c.SetReadDeadline(time.Time{}) // busy: no idle timeout
	}
	st.remoteDone = f.StreamEnded()
	cc.mu.Unlock()

	switch {
	case f.Truncated:
		st.req = &httpmsg.Request{Proto: httpmsg.ProtoHTTP2}
		cc.dispatchReply(st, simpleResponse(431, "Request Header Fields Too Large", "request headers exceed LightProxy's limit", false))
	case err != nil:
		cc.markReset(st)
		cc.rst(id, http2.ErrCodeProtocol)
		cc.finish(st)
	default:
		if !st.remoteDone && req.Headers.HasToken("expect", "100-continue") {
			_ = cc.writeHeaders(id, 100, nil, false)
		}
		if st.remoteDone {
			cc.dispatch(st)
		}
	}
	return 0, true
}

// h2Request converts a decoded header block into LightProxy's HTTP/2 text
// form: :method and :path go to the request line, every other field stays
// in order (the framer has already rejected invalid names and values, so no
// field can break the text form with a line break).
func h2Request(f *http2.MetaHeadersFrame) (*httpmsg.Request, error) {
	req := &httpmsg.Request{Proto: httpmsg.ProtoHTTP2}
	gotMethod, gotPath := false, false
	for _, hf := range f.Fields {
		switch {
		case hf.Name == ":method" && !gotMethod:
			req.Method, gotMethod = hf.Value, true
			continue
		case hf.Name == ":path" && !gotPath:
			req.Target, gotPath = hf.Value, true
			continue
		}
		req.Headers = append(req.Headers, httpmsg.Header{Name: hf.Name, Value: hf.Value})
	}
	if req.Method == "" {
		return req, errors.New("missing :method")
	}
	if req.Method != "CONNECT" && (req.Target == "" || req.Headers.Get(":scheme") == "") {
		return req, errors.New("missing :path or :scheme")
	}
	return req, nil
}

func (cc *h2Conn) onData(f *http2.DataFrame) (http2.ErrCode, bool) {
	n := f.Length // includes padding, which counts against flow control
	if n > 0 && cc.write(func(fr *http2.Framer) error { return fr.WriteWindowUpdate(0, n) }) != nil {
		return 0, false
	}
	cc.mu.Lock()
	st := cc.streams[f.StreamID]
	if st == nil || st.remoteDone || st.tooLarge || st.reset {
		known := f.StreamID <= cc.maxStreamID
		cc.mu.Unlock()
		if !known {
			return http2.ErrCodeProtocol, false
		}
		// Data for a stream LightProxy already finished (e.g. after an
		// early 413) is dropped silently; data after END_STREAM is an error.
		if st != nil && st.remoteDone {
			cc.rst(f.StreamID, http2.ErrCodeStreamClosed)
		}
		return 0, true
	}
	data := f.Data()
	if int64(st.body.Len()+len(data)) > cc.p.cfg.MaxBody {
		st.tooLarge = true
		cc.mu.Unlock()
		cc.dispatchReply(st, simpleResponse(413, "Payload Too Large", "request body exceeds LightProxy's buffer limit", false))
		return 0, true
	}
	st.body.Write(data)
	st.remoteDone = f.StreamEnded()
	cc.mu.Unlock()
	if st.remoteDone {
		cc.dispatch(st)
	} else if n > 0 {
		id := f.StreamID
		_ = cc.write(func(fr *http2.Framer) error { return fr.WriteWindowUpdate(id, n) })
	}
	return 0, true
}

// dispatch hands a complete request to its own goroutine.
func (cc *h2Conn) dispatch(st *h2Stream) {
	cc.mu.Lock()
	if st.dispatched {
		cc.mu.Unlock()
		return
	}
	st.dispatched = true
	cc.mu.Unlock()
	cc.wg.Add(1)
	go func() {
		defer cc.wg.Done()
		defer cc.finish(st)
		defer func() {
			if r := recover(); r != nil {
				cc.p.cfg.Logger.Error("proxy: panic in HTTP/2 stream handler", "err", r)
			}
		}()
		cc.p.handleH2Stream(cc, st)
	}()
}

// dispatchReply answers a stream with a LightProxy-generated response
// without forwarding anything.
func (cc *h2Conn) dispatchReply(st *h2Stream, resp *httpmsg.Response) {
	cc.mu.Lock()
	st.dispatched = true
	cc.mu.Unlock()
	cc.wg.Add(1)
	go func() {
		defer cc.wg.Done()
		defer cc.finish(st)
		cc.respond(st, resp)
	}()
}

// finish forgets a stream once its response is done. If the client is
// still sending, the stream is closed with NO_ERROR (RFC 9113 §8.1).
func (cc *h2Conn) finish(st *h2Stream) {
	cc.mu.Lock()
	delete(cc.streams, st.id)
	pending := !st.remoteDone && !st.reset
	if len(cc.streams) == 0 && !cc.closed {
		_ = cc.c.SetReadDeadline(time.Now().Add(clientIdle))
	}
	cc.mu.Unlock()
	st.cancel()
	if pending {
		cc.rst(st.id, http2.ErrCodeNo)
	}
}

// writeHeaders sends a response header block. Header names are lower-cased
// and HTTP/1 connection-level fields are dropped, as HTTP/2 requires.
func (cc *h2Conn) writeHeaders(id uint32, status int, hs httpmsg.Headers, end bool) error {
	drop := map[string]bool{}
	for _, v := range hs.Values("Connection") {
		for _, t := range strings.Split(v, ",") {
			drop[strings.ToLower(strings.TrimSpace(t))] = true
		}
	}
	return cc.write(func(fr *http2.Framer) error {
		cc.hbuf.Reset()
		if err := cc.henc.WriteField(hpack.HeaderField{Name: ":status", Value: strconv.Itoa(status)}); err != nil {
			return err
		}
		for _, h := range hs {
			name := strings.ToLower(h.Name)
			if name == "" || httpmsg.IsPseudoHeader(name) || httpmsg.IsConnectionSpecific(name) || drop[name] {
				continue
			}
			if err := cc.henc.WriteField(hpack.HeaderField{Name: name, Value: h.Value}); err != nil {
				return err
			}
		}
		block := cc.hbuf.Bytes()
		max := int(cc.peerMaxFrame.Load())
		for first := true; first || len(block) > 0; first = false {
			chunk := block
			if len(chunk) > max {
				chunk = chunk[:max]
			}
			block = block[len(chunk):]
			var err error
			if first {
				err = fr.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: chunk, EndStream: end, EndHeaders: len(block) == 0})
			} else {
				err = fr.WriteContinuation(id, len(block) == 0, chunk)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// writeData sends body bytes within the client's flow-control windows.
func (cc *h2Conn) writeData(st *h2Stream, data []byte, end bool) error {
	if len(data) == 0 && !end {
		return nil
	}
	for {
		n := 0
		if len(data) > 0 {
			cc.mu.Lock()
			for !cc.closed && !st.reset && (cc.connSendWin <= 0 || st.sendWin <= 0) {
				cc.cond.Wait()
			}
			if cc.closed || st.reset {
				cc.mu.Unlock()
				return errStreamGone
			}
			n = int(min(int64(len(data)), cc.connSendWin, st.sendWin, int64(cc.peerMaxFrame.Load())))
			cc.connSendWin -= int64(n)
			st.sendWin -= int64(n)
			cc.mu.Unlock()
		}
		chunk, last := data[:n], end && n == len(data)
		if err := cc.write(func(fr *http2.Framer) error { return fr.WriteData(st.id, last, chunk) }); err != nil {
			return err
		}
		data = data[n:]
		if len(data) == 0 {
			return nil
		}
	}
}

// respond sends a complete, buffered response.
func (cc *h2Conn) respond(st *h2Stream, resp *httpmsg.Response) {
	if err := cc.writeHeaders(st.id, resp.StatusCode, resp.Headers, len(resp.Body) == 0); err != nil {
		return
	}
	_ = cc.writeData(st, resp.Body, true)
}

var errMisdirected = errors.New("this connection is for a different host")

// h2Target determines where an HTTP/2 request goes. Inside a CONNECT tunnel
// that is the tunnel's target; a request for another host is refused with
// 421 so the client opens a connection for it (HTTP/2 connection reuse
// across hosts). Without a tunnel (cleartext HTTP/2 to the proxy port),
// :scheme and :authority name the target.
func (p *Proxy) h2Target(req *httpmsg.Request, fixed *sender.Target) (sender.Target, bool, error) {
	authority := req.Authority()
	if fixed != nil {
		t := *fixed
		if authority != "" && net.ParseIP(t.Host) == nil {
			if h, _, err := splitHostPortDefault(authority, t.Port); err == nil && h != "" && !strings.EqualFold(h, t.Host) {
				return t, false, errMisdirected
			}
		}
		return t, false, nil
	}
	if authority == "" {
		return sender.Target{}, true, nil
	}
	t := sender.Target{TLS: req.Headers.Get(":scheme") == "https"}
	def := 80
	if t.TLS {
		def = 443
	}
	var err error
	if t.Host, t.Port, err = splitHostPortDefault(authority, def); err != nil || t.Host == "" {
		return sender.Target{}, false, fmt.Errorf("invalid :authority %q", authority)
	}
	return t, false, nil
}

// handleH2Stream is handleRequest for one HTTP/2 stream.
func (p *Proxy) handleH2Stream(cc *h2Conn, st *h2Stream) {
	ctx := st.ctx
	req := st.req
	req.Body = st.body.Bytes()
	if req.Headers.HasToken("expect", "100-continue") {
		req.Headers = req.Headers.Del("expect") // answered already, as on HTTP/1.1
	}
	if req.Method == "CONNECT" {
		cc.respond(st, simpleResponse(405, "Method Not Allowed", "CONNECT over HTTP/2 is not supported by LightProxy", false))
		return
	}
	target, local, err := p.h2Target(req, cc.fixed)
	if errors.Is(err, errMisdirected) {
		cc.respond(st, simpleResponse(421, "Misdirected Request", err.Error(), false))
		return
	}
	if err != nil {
		cc.respond(st, simpleResponse(400, "Bad Request", err.Error(), false))
		return
	}
	if local || p.isSelf(target) {
		cc.respond(st, p.localResponse(req))
		return
	}

	ex := &Exchange{Target: target, Request: req, Start: time.Now(), ListenerPort: p.selfPort, ClientProto: httpmsg.ProtoHTTP2}
	defer func() {
		if ex.Duration == 0 {
			ex.Duration = time.Since(ex.Start)
		}
		if p.cfg.Hooks.OnComplete != nil {
			p.cfg.Hooks.OnComplete(ex)
		}
	}()

	if p.cfg.Hooks.OnRequest != nil && !p.cfg.Hooks.OnRequest(ctx, ex) {
		ex.Err = errDropped
		cc.respond(st, simpleResponse(403, "Forbidden", "Request dropped by LightProxy", false))
		return
	}
	req = ex.Request
	ex.Start = time.Now()

	// The upstream connection is HTTP/1.1: send the translated copy, keep
	// the HTTP/2 original in the exchange.
	up := req.ToHTTP1()
	ex.UpstreamProto = httpmsg.NormalizeProto(up.Proto)
	xch, err := p.cfg.Sender.RoundTrip(ctx, target, up.Bytes(), up.Method, false)
	if err != nil {
		ex.Err = err
		cc.respond(st, simpleResponse(502, "Bad Gateway", "LightProxy could not reach "+target.Addr()+": "+err.Error(), false))
		return
	}
	ex.Response = xch.Response
	ex.RemoteIP = xch.RemoteIP
	if xch.Response.StatusCode == 101 {
		xch.Close(false)
		ex.Err = errors.New("upstream switched protocols, which HTTP/2 cannot carry")
		cc.respond(st, simpleResponse(502, "Bad Gateway", ex.Err.Error(), false))
		return
	}

	wantResp := p.cfg.Hooks.WantResponse != nil && p.cfg.Hooks.WantResponse(ex)
	streamable := isStreamingType(xch.Response) && !wantResp
	if streamable || (xch.Kind == httpmsg.BodyLength && xch.Length > p.cfg.MaxBody && !wantResp) {
		p.streamH2(cc, st, ex, xch, nil)
		return
	}
	respBody, err := httpmsg.ReadAllLimited(xch.Body, p.cfg.MaxBody)
	if err == httpmsg.ErrBodyTooLarge {
		p.streamH2(cc, st, ex, xch, respBody)
		return
	}
	if err != nil {
		xch.Close(false)
		ex.Err = fmt.Errorf("reading upstream response: %w", err)
		cc.respond(st, simpleResponse(502, "Bad Gateway", ex.Err.Error(), false))
		return
	}
	xch.Close(true)
	ex.Duration = time.Since(ex.Start)
	resp := xch.Response
	resp.Body = respBody
	if xch.Kind == httpmsg.BodyChunked || xch.Kind == httpmsg.BodyUntilClose {
		resp.Headers = resp.Headers.Del("Transfer-Encoding").Set("Content-Length", strconv.Itoa(len(respBody)))
	}
	ex.Response = resp

	if wantResp && p.cfg.Hooks.OnResponse != nil {
		if !p.cfg.Hooks.OnResponse(ctx, ex) {
			ex.Err = errDropped
			cc.markReset(st)
			cc.rst(st.id, http2.ErrCodeCancel)
			return
		}
		resp = ex.Response
	}
	cc.respond(st, resp)
}

// streamH2 relays a response body as it arrives (SSE, media, very large
// bodies), keeping a prefix for history. prefix holds body bytes already read.
func (p *Proxy) streamH2(cc *h2Conn, st *h2Stream, ex *Exchange, xch *sender.Exchange, prefix []byte) {
	// If the client resets the stream, stop reading from upstream.
	stop := context.AfterFunc(st.ctx, func() { xch.Close(false) })
	resp := xch.Response
	capture := &limitedBuffer{max: captureLimit}
	capture.Write(prefix)
	ok := func() bool {
		if cc.writeHeaders(st.id, resp.StatusCode, resp.Headers, false) != nil {
			return false
		}
		if cc.writeData(st, prefix, false) != nil {
			return false
		}
		buf := make([]byte, 32<<10)
		for {
			n, err := xch.Body.Read(buf)
			if n > 0 {
				capture.Write(buf[:n])
				if cc.writeData(st, buf[:n], false) != nil {
					return false
				}
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				if xch.Kind == httpmsg.BodyUntilClose && isClosedErr(err) {
					break
				}
				ex.Err = err
				return false
			}
		}
		return cc.writeData(st, nil, true) == nil
	}()
	stop()
	if !ok {
		cc.markReset(st)
		cc.rst(st.id, http2.ErrCodeInternal)
	}
	xch.Close(ok && xch.Kind != httpmsg.BodyUntilClose)
	ex.Duration = time.Since(ex.Start)
	r := *resp
	r.Body = capture.Bytes()
	ex.Response = &r
	ex.Truncated = capture.truncated || len(prefix) > 0
}
