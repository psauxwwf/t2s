package tun

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xtaci/kcp-go/v5"
	"github.com/xtaci/smux"

	"www.bamsoftware.com/git/dnstt.git/dns"
	"www.bamsoftware.com/git/dnstt.git/noise"
	"www.bamsoftware.com/git/dnstt.git/turbotunnel"

	"t2s/internal/config"
)

const (
	numPadding          = 3
	idleTimeout         = 2 * time.Minute
	numPaddingForPoll   = 8
	initPollDelay       = 500 * time.Millisecond
	maxPollDelay        = 10 * time.Second
	pollDelayMultiplier = 2.0
	pollLimit           = 16

	defaultRetryAfter = 10 * time.Second
	dialTimeout       = 30 * time.Second
	dohSenders        = 32

	dnsFlagResponse = 0x8000
	dnsRcodeMask    = 0x000f
)

var base32Encoding = base32.StdEncoding.WithPadding(base32.NoPadding)

type dnsttBackend struct {
	resolver string
	pubkey   string
	domain   string
	listen   string
	ip       string
	logger   *slog.Logger
	*tunnel
}

func newDNSTT(cfg *config.Config, logger *slog.Logger) *dnsttBackend {
	return &dnsttBackend{
		resolver: cfg.DNSTT.Resolver,
		pubkey:   cfg.DNSTT.Pubkey,
		domain:   cfg.DNSTT.Domain,
		listen:   net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.RelayPort)),
		ip:       cfg.DNSTT.IP,
		logger:   logger,
		tunnel: newTunnel(
			cfg.Interface.Device,
			config.ProtoSocks,
			cfg.DNSTT.Username,
			cfg.DNSTT.Password,
			"127.0.0.1",
			"",
			cfg.RelayPort,
		),
	}
}

func (d *dnsttBackend) Host() string { return d.ip }

func (d *dnsttBackend) Run(ctx context.Context) <-chan error {
	errch := d.tunnel.start(ctx)
	client, err := newDNSTTClient(ctx, d.resolver, d.pubkey, d.domain, d.listen, d.logger)
	if err != nil {
		report(errch, fmt.Errorf("dnstt: %w", err))
		return errch
	}
	go func() {
		if err := client.run(ctx); err != nil && ctx.Err() == nil {
			report(errch, fmt.Errorf("dnstt: %w", err))
		}
	}()
	return errch
}

type dnsttClient struct {
	logger *slog.Logger
	local  *net.TCPAddr
	pubkey []byte
	domain dns.Name
	remote net.Addr
	pconn  *dnsPacketConn
}

func newDNSTTClient(
	ctx context.Context,
	resolver, pubkey, domain, listen string,
	logger *slog.Logger,
) (*dnsttClient, error) {
	parsedDomain, err := dns.ParseName(domain)
	if err != nil {
		return nil, fmt.Errorf("parse domain: %w", err)
	}
	local, err := net.ResolveTCPAddr("tcp", listen)
	if err != nil {
		return nil, fmt.Errorf("resolve listen address: %w", err)
	}
	key, err := noise.DecodeKey(pubkey)
	if err != nil {
		return nil, fmt.Errorf("parse pubkey: %w", err)
	}
	if len(key) == 0 {
		return nil, errors.New("pubkey is empty")
	}
	remote, transport, err := resolverConn(ctx, resolver, logger)
	if err != nil {
		return nil, fmt.Errorf("create dnstt transport: %w", err)
	}
	return &dnsttClient{
		logger: logger,
		pubkey: key,
		domain: parsedDomain,
		local:  local,
		remote: remote,
		pconn:  newDNSPacketConn(transport, remote, parsedDomain, logger),
	}, nil
}

func resolverConn(ctx context.Context, resolver string, logger *slog.Logger) (net.Addr, net.PacketConn, error) {
	if !strings.Contains(resolver, "://") {
		addr := resolver
		if _, _, err := net.SplitHostPort(addr); err != nil {
			addr = net.JoinHostPort(addr, "53")
		}
		remote, err := net.ResolveUDPAddr("udp", addr)
		if err != nil {
			return nil, nil, fmt.Errorf("resolve UDP address: %w", err)
		}
		conn, err := net.ListenUDP("udp", nil)
		if err != nil {
			return nil, nil, fmt.Errorf("listen UDP: %w", err)
		}
		return remote, conn, nil
	}

	u, err := url.Parse(resolver)
	if err != nil {
		return nil, nil, fmt.Errorf("parse resolver: %w", err)
	}
	switch u.Scheme {
	case "udp":
		remote, err := net.ResolveUDPAddr("udp", hostPortFromURL(u, "53"))
		if err != nil {
			return nil, nil, fmt.Errorf("resolve UDP address: %w", err)
		}
		conn, err := net.ListenUDP("udp", nil)
		if err != nil {
			return nil, nil, fmt.Errorf("listen UDP: %w", err)
		}
		return remote, conn, nil
	case "dot":
		addr := hostPortFromURL(u, "853")
		conn, err := newTLSPacketConn(ctx, addr, (&tls.Dialer{}).DialContext, logger)
		if err != nil {
			return nil, nil, fmt.Errorf("create DoT connection: %w", err)
		}
		return turbotunnel.DummyAddr{}, conn, nil
	case "https":
		base, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			base = &http.Transport{}
		}
		transport := base.Clone()
		transport.Proxy = nil
		conn := newHTTPPacketConn(ctx, transport, resolver, dohSenders, logger)
		return turbotunnel.DummyAddr{}, conn, nil
	default:
		return nil, nil, fmt.Errorf("unsupported resolver scheme %q", u.Scheme)
	}
}

func hostPortFromURL(u *url.URL, defaultPort string) string {
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = defaultPort
	}
	return net.JoinHostPort(host, port)
}

func (d *dnsttClient) run(ctx context.Context) error {
	defer d.pconn.Close()

	ln, err := net.ListenTCP("tcp", d.local)
	if err != nil {
		return fmt.Errorf("open local listener: %w", err)
	}
	defer ln.Close()

	mtu := dnsNameCapacity(d.domain) - 8 - 1 - numPadding - 1
	if mtu < 80 {
		return fmt.Errorf("domain %s leaves only %d bytes for payload", d.domain, mtu)
	}
	d.logger.Info("effective MTU", "mtu", mtu)

	conn, err := kcp.NewConn2(d.remote, nil, 0, 0, d.pconn)
	if err != nil {
		return fmt.Errorf("open KCP connection: %w", err)
	}
	defer func() {
		d.logger.Debug("end session", "conv", fmt.Sprintf("%08x", conn.GetConv()))
		conn.Close()
	}()
	d.logger.Info("begin session", "conv", fmt.Sprintf("%08x", conn.GetConv()))

	conn.SetStreamMode(true)
	conn.SetNoDelay(0, 0, 0, 1)
	conn.SetWindowSize(turbotunnel.QueueSize/2, turbotunnel.QueueSize/2)
	if ok := conn.SetMtu(mtu); !ok {
		return fmt.Errorf("set KCP MTU to %d", mtu)
	}

	rw, err := noise.NewClient(conn, d.pubkey)
	if err != nil {
		return fmt.Errorf("create noise client: %w", err)
	}

	smuxConfig := smux.DefaultConfig()
	smuxConfig.Version = 2
	smuxConfig.KeepAliveTimeout = idleTimeout
	smuxConfig.MaxStreamBuffer = 1 * 1024 * 1024
	sess, err := smux.Client(rw, smuxConfig)
	if err != nil {
		return fmt.Errorf("open smux session: %w", err)
	}
	defer sess.Close()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			ln.Close()
			d.pconn.Close()
		case <-done:
		}
	}()

	for {
		local, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Temporary() {
				continue
			}
			return fmt.Errorf("accept local connection: %w", err)
		}
		localConn, ok := local.(*net.TCPConn)
		if !ok {
			local.Close()
			continue
		}
		go func() {
			defer localConn.Close()
			if err := handle(localConn, sess, conn.GetConv(), d.logger); err != nil {
				d.logger.Warn("handle connection", "error", err)
			}
		}()
	}
}

func dnsNameCapacity(domain dns.Name) int {
	capacity := 255
	capacity -= 1
	for _, label := range domain {
		capacity -= len(label) + 1
	}
	capacity = capacity * 63 / 64
	capacity = capacity * 5 / 8
	return capacity
}

func handle(local *net.TCPConn, sess *smux.Session, conv uint32, logger *slog.Logger) error {
	stream, err := sess.OpenStream()
	if err != nil {
		return fmt.Errorf("session %08x open stream: %w", conv, err)
	}
	defer func() {
		logger.Debug("end stream", "conv", fmt.Sprintf("%08x", conv), "stream_id", stream.ID())
		stream.Close()
	}()
	logger.Debug("begin stream", "conv", fmt.Sprintf("%08x", conv), "stream_id", stream.ID())

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, copyErr := io.Copy(stream, local)
		if copyErr != nil && !errors.Is(copyErr, io.EOF) && !errors.Is(copyErr, io.ErrClosedPipe) {
			logger.Warn("copy stream<-local", "conv", fmt.Sprintf("%08x", conv), "stream_id", stream.ID(), "error", copyErr)
		}
		local.CloseRead()
		stream.Close()
	}()
	go func() {
		defer wg.Done()
		_, copyErr := io.Copy(local, stream)
		if copyErr != nil && !errors.Is(copyErr, io.EOF) && !errors.Is(copyErr, io.ErrClosedPipe) {
			logger.Warn("copy local<-stream", "conv", fmt.Sprintf("%08x", conv), "stream_id", stream.ID(), "error", copyErr)
		}
		local.CloseWrite()
	}()
	wg.Wait()
	return nil
}

type dnsPacketConn struct {
	clientID  turbotunnel.ClientID
	domain    dns.Name
	pollChan  chan struct{}
	transport net.PacketConn
	addr      net.Addr
	logger    *slog.Logger
	done      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
	*turbotunnel.QueuePacketConn
}

func newDNSPacketConn(transport net.PacketConn, addr net.Addr, domain dns.Name, logger *slog.Logger) *dnsPacketConn {
	clientID := turbotunnel.NewClientID()
	c := &dnsPacketConn{
		clientID:        clientID,
		domain:          domain,
		pollChan:        make(chan struct{}, pollLimit),
		transport:       transport,
		addr:            addr,
		logger:          logger,
		done:            make(chan struct{}),
		QueuePacketConn: turbotunnel.NewQueuePacketConn(clientID, 0),
	}
	c.wg.Add(2)
	go func() {
		defer c.wg.Done()
		if err := c.recvLoop(); err != nil {
			select {
			case <-c.done:
			default:
				logger.Warn("recvLoop", "error", err)
			}
		}
	}()
	go func() {
		defer c.wg.Done()
		if err := c.sendLoop(); err != nil {
			select {
			case <-c.done:
			default:
				logger.Warn("sendLoop", "error", err)
			}
		}
	}()
	return c
}

func (c *dnsPacketConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		close(c.done)
		err = errors.Join(c.transport.Close(), c.QueuePacketConn.Close())
	})
	c.wg.Wait()
	return err
}

func dnsResponsePayload(resp *dns.Message, domain dns.Name) []byte {
	if resp.Flags&dnsFlagResponse != dnsFlagResponse {
		return nil
	}
	if resp.Flags&dnsRcodeMask != dns.RcodeNoError {
		return nil
	}
	if len(resp.Answer) != 1 {
		return nil
	}
	answer := resp.Answer[0]
	if _, ok := answer.Name.TrimSuffix(domain); !ok {
		return nil
	}
	if answer.Type != dns.RRTypeTXT {
		return nil
	}
	payload, err := dns.DecodeRDataTXT(answer.Data)
	if err != nil {
		return nil
	}
	return payload
}

func nextPacket(r *bytes.Reader) ([]byte, error) {
	var n uint16
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return nil, err
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return p, nil
}

func (c *dnsPacketConn) recvLoop() error {
	var buf [4096]byte
	for {
		n, addr, err := c.transport.ReadFrom(buf[:])
		if err != nil {
			select {
			case <-c.done:
				return nil
			default:
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Temporary() {
				c.logger.Debug("ReadFrom temporary error", "error", err)
				continue
			}
			return err
		}

		resp, err := dns.MessageFromWireFormat(buf[:n])
		if err != nil {
			c.logger.Debug("MessageFromWireFormat", "error", err)
			continue
		}

		payload := dnsResponsePayload(&resp, c.domain)
		r := bytes.NewReader(payload)
		hasPacket := false
		for {
			p, err := nextPacket(r)
			if err != nil {
				break
			}
			hasPacket = true
			c.QueuePacketConn.QueueIncoming(p, addr)
		}
		if hasPacket {
			select {
			case c.pollChan <- struct{}{}:
			default:
			}
		}
	}
}

func chunks(p []byte, n int) [][]byte {
	var result [][]byte
	for len(p) > 0 {
		size := min(len(p), n)
		result = append(result, p[:size])
		p = p[size:]
	}
	return result
}

func (c *dnsPacketConn) send(transport net.PacketConn, p []byte, addr net.Addr) error {
	if len(p) >= 224 {
		return fmt.Errorf("packet too long: %d bytes", len(p))
	}
	var buf bytes.Buffer
	buf.Write(c.clientID[:])
	padding := numPadding
	if len(p) == 0 {
		padding = numPaddingForPoll
	}
	buf.WriteByte(byte(224 + padding))
	if _, err := io.CopyN(&buf, rand.Reader, int64(padding)); err != nil {
		return fmt.Errorf("padding: %w", err)
	}
	if len(p) > 0 {
		buf.WriteByte(byte(len(p)))
		buf.Write(p)
	}

	encoded := make([]byte, base32Encoding.EncodedLen(buf.Len()))
	base32Encoding.Encode(encoded, buf.Bytes())
	encoded = bytes.ToLower(encoded)
	labels := chunks(encoded, 63)
	labels = append(labels, c.domain...)
	name, err := dns.NewName(labels)
	if err != nil {
		return err
	}

	var id uint16
	if err := binary.Read(rand.Reader, binary.BigEndian, &id); err != nil {
		return fmt.Errorf("query ID: %w", err)
	}
	query := &dns.Message{
		ID:    id,
		Flags: 0x0100,
		Question: []dns.Question{
			{Name: name, Type: dns.RRTypeTXT, Class: dns.ClassIN},
		},
		Additional: []dns.RR{
			{Name: dns.Name{}, Type: dns.RRTypeOPT, Class: 4096, TTL: 0, Data: []byte{}},
		},
	}
	wire, err := query.WireFormat()
	if err != nil {
		return err
	}
	_, err = transport.WriteTo(wire, addr)
	return err
}

func (c *dnsPacketConn) sendLoop() error {
	pollDelay := initPollDelay
	pollTimer := time.NewTimer(pollDelay)
	defer pollTimer.Stop()
	outgoing := c.QueuePacketConn.OutgoingQueue(c.addr)

	for {
		var p []byte
		pollTimerExpired := false
		select {
		case <-c.done:
			return nil
		case p = <-outgoing:
		default:
			select {
			case <-c.done:
				return nil
			case p = <-outgoing:
			case <-c.pollChan:
			case <-pollTimer.C:
				pollTimerExpired = true
			}
		}

		if len(p) > 0 {
			select {
			case <-c.pollChan:
			default:
			}
		}
		if pollTimerExpired {
			pollDelay = min(time.Duration(float64(pollDelay)*pollDelayMultiplier), maxPollDelay)
		} else {
			if !pollTimer.Stop() {
				select {
				case <-pollTimer.C:
				default:
				}
			}
			pollDelay = initPollDelay
		}
		pollTimer.Reset(pollDelay)

		if err := c.send(c.transport, p, c.addr); err != nil {
			select {
			case <-c.done:
				return nil
			default:
			}
			c.logger.Debug("send", "error", err)
		}
	}
}

type httpPacketConn struct {
	client    *http.Client
	urlString string
	logger    *slog.Logger
	cancel    context.CancelFunc

	notBefore     time.Time
	notBeforeLock sync.RWMutex

	done      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
	*turbotunnel.QueuePacketConn
}

func newHTTPPacketConn(ctx context.Context, rt http.RoundTripper, urlString string, numSenders int, logger *slog.Logger) *httpPacketConn {
	runCtx, cancel := context.WithCancel(ctx)
	c := &httpPacketConn{
		client: &http.Client{
			Transport: rt,
			Timeout:   time.Minute,
		},
		urlString:       urlString,
		logger:          logger,
		cancel:          cancel,
		done:            make(chan struct{}),
		QueuePacketConn: turbotunnel.NewQueuePacketConn(turbotunnel.DummyAddr{}, 0),
	}
	for range numSenders {
		c.wg.Go(func() {
			c.sendLoop(runCtx)
		})
	}
	return c
}

func (c *httpPacketConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		close(c.done)
		c.cancel()
		err = c.QueuePacketConn.Close()
	})
	c.wg.Wait()
	return err
}

func (c *httpPacketConn) send(ctx context.Context, p []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.urlString, bytes.NewReader(p))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/dns-message")
	req.Header.Set("Content-Type", "application/dns-message")
	req.Header.Set("User-Agent", "")

	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		if contentType := resp.Header.Get("Content-Type"); contentType != "application/dns-message" {
			return fmt.Errorf("unknown HTTP response Content-Type %q", contentType)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64000))
		if err != nil {
			return fmt.Errorf("read DoH response: %w", err)
		}
		c.QueuePacketConn.QueueIncoming(body, turbotunnel.DummyAddr{})
	default:
		now := time.Now()
		var retryAfter time.Time
		if value := resp.Header.Get("Retry-After"); value != "" {
			retryAfter, err = parseRetryAfter(value, now)
			if err != nil {
				c.logger.Warn("cannot parse Retry-After", "value", value, "error", err)
			}
		}
		if retryAfter.IsZero() {
			retryAfter = now.Add(defaultRetryAfter)
		}
		if retryAfter.Before(now) {
			c.logger.Warn("Retry-After in the past", "status", resp.Status, "past_by", now.Sub(retryAfter))
			return nil
		}
		c.notBeforeLock.Lock()
		if retryAfter.After(c.notBefore) {
			c.logger.Warn("ceasing DoH sends", "status", resp.Status, "delay", retryAfter.Sub(now))
			c.notBefore = retryAfter
		}
		c.notBeforeLock.Unlock()
	}
	return nil
}

func (c *httpPacketConn) sendLoop(ctx context.Context) {
	outgoing := c.QueuePacketConn.OutgoingQueue(turbotunnel.DummyAddr{})
	for {
		var p []byte
		select {
		case <-c.done:
			return
		case <-ctx.Done():
			return
		case p = <-outgoing:
		}

		c.notBeforeLock.RLock()
		notBefore := c.notBefore
		c.notBeforeLock.RUnlock()
		if wait := time.Until(notBefore); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-c.done:
				timer.Stop()
				return
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}

		if err := c.send(ctx, p); err != nil {
			select {
			case <-c.done:
				return
			case <-ctx.Done():
				return
			default:
			}
			c.logger.Warn("HTTP sendLoop", "error", err)
		}
	}
}

func parseRetryAfter(value string, now time.Time) (time.Time, error) {
	if t, err := http.ParseTime(value); err == nil {
		return t, nil
	}
	seconds, err := strconv.ParseUint(value, 10, 32)
	if err != nil {
		return time.Time{}, err
	}
	return now.Add(time.Duration(seconds) * time.Second), nil
}

type tlsPacketConn struct {
	logger *slog.Logger
	dial   func(ctx context.Context) (net.Conn, error)
	cancel context.CancelFunc

	connMu sync.Mutex
	conn   net.Conn

	done      chan struct{}
	closeOnce sync.Once
	queueOnce sync.Once
	queueErr  error
	wg        sync.WaitGroup
	*turbotunnel.QueuePacketConn
}

func (c *tlsPacketConn) closeQueue() error {
	c.queueOnce.Do(func() {
		c.queueErr = c.QueuePacketConn.Close()
	})
	return c.queueErr
}

func newTLSPacketConn(
	ctx context.Context,
	addr string,
	dialTLSContext func(ctx context.Context, network, addr string) (net.Conn, error),
	logger *slog.Logger,
) (*tlsPacketConn, error) {
	dial := func(dialCtx context.Context) (net.Conn, error) {
		timeoutCtx, cancel := context.WithTimeout(dialCtx, dialTimeout)
		defer cancel()
		return dialTLSContext(timeoutCtx, "tcp", addr)
	}

	runCtx, cancel := context.WithCancel(ctx)
	conn, err := dial(runCtx)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("dial %s: %w", addr, err)
	}
	c := &tlsPacketConn{
		logger:          logger,
		dial:            dial,
		cancel:          cancel,
		conn:            conn,
		done:            make(chan struct{}),
		QueuePacketConn: turbotunnel.NewQueuePacketConn(turbotunnel.DummyAddr{}, 0),
	}
	c.wg.Add(1)
	go c.serve(runCtx)
	return c, nil
}

func (c *tlsPacketConn) setConn(conn net.Conn) {
	c.connMu.Lock()
	c.conn = conn
	c.connMu.Unlock()
}

func (c *tlsPacketConn) closeConn() {
	c.connMu.Lock()
	conn := c.conn
	c.conn = nil
	c.connMu.Unlock()
	if conn != nil {
		conn.Close()
	}
}

func (c *tlsPacketConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		close(c.done)
		c.cancel()
		c.closeConn()
		err = c.closeQueue()
	})
	c.wg.Wait()
	return err
}

func (c *tlsPacketConn) serve(ctx context.Context) {
	defer c.wg.Done()
	for {
		c.connMu.Lock()
		conn := c.conn
		c.connMu.Unlock()
		if conn == nil {
			return
		}

		connCtx, cancel := context.WithCancel(ctx)
		var connWG sync.WaitGroup
		connWG.Add(2)
		go func() {
			defer connWG.Done()
			if err := c.recvLoop(conn); err != nil && connCtx.Err() == nil {
				c.logger.Warn("DoT recvLoop", "error", err)
			}
			cancel()
		}()
		go func() {
			defer connWG.Done()
			if err := c.sendLoop(connCtx, conn); err != nil && connCtx.Err() == nil {
				c.logger.Warn("DoT sendLoop", "error", err)
			}
			cancel()
		}()
		go func() {
			<-connCtx.Done()
			conn.Close()
		}()
		connWG.Wait()
		cancel()
		conn.Close()

		select {
		case <-ctx.Done():
			return
		case <-c.done:
			return
		default:
		}

		newConn, err := c.dial(ctx)
		if err != nil {
			c.logger.Warn("DoT dial", "error", err)
			_ = c.closeQueue()
			return
		}
		c.setConn(newConn)
	}
}

func (c *tlsPacketConn) recvLoop(conn net.Conn) error {
	br := bufio.NewReader(conn)
	for {
		var length uint16
		if err := binary.Read(br, binary.BigEndian, &length); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		p := make([]byte, int(length))
		if _, err := io.ReadFull(br, p); err != nil {
			return err
		}
		c.QueuePacketConn.QueueIncoming(p, turbotunnel.DummyAddr{})
	}
}

func (c *tlsPacketConn) sendLoop(ctx context.Context, conn net.Conn) error {
	bw := bufio.NewWriter(conn)
	outgoing := c.QueuePacketConn.OutgoingQueue(turbotunnel.DummyAddr{})
	for {
		var p []byte
		select {
		case <-ctx.Done():
			return nil
		case <-c.done:
			return nil
		case p = <-outgoing:
		}
		length := uint16(len(p))
		if int(length) != len(p) {
			return fmt.Errorf("dns message too large: %d", len(p))
		}
		if err := binary.Write(bw, binary.BigEndian, &length); err != nil {
			return err
		}
		if _, err := bw.Write(p); err != nil {
			return err
		}
		if err := bw.Flush(); err != nil {
			return err
		}
	}
}
