package cli

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/swipt-automation/swipt/api"

	"github.com/coder/websocket"
	"google.golang.org/protobuf/proto"
)

const (
	largestRPCMessage    = 128 << 20
	resolveHostLimit     = 5 * time.Second
	grpcWebContentType   = "application/grpc-web+proto"
	webSocketSubprotocol = "grpc-websockets"
)

var httpTransport = &http.Transport{
	Proxy: func(req *http.Request) (*url.URL, error) {
		host := req.URL.Hostname()
		if strings.HasSuffix(strings.ToLower(host), ".local") {
			return nil, nil
		}
		if addr, err := netip.ParseAddr(host); err == nil && (addr.IsPrivate() || addr.IsLinkLocalUnicast()) {
			return nil, nil
		}
		return http.ProxyFromEnvironment(req)
	},
	DialContext: func(ctx context.Context, network string, addr string) (net.Conn, error) {
		var dialer net.Dialer
		host, port, err := net.SplitHostPort(addr)
		if err == nil && net.ParseIP(host) == nil {
			ips, lookupErr := net.DefaultResolver.LookupIP(ctx, "ip4", host)
			if lookupErr == nil && len(ips) > 0 {
				return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
			}
		}
		return dialer.DialContext(ctx, network, addr)
	},
}

var sharedHTTPClient = &http.Client{Transport: httpTransport}

var httpStatusToRPC = map[int]int{
	400: codeInternal,
	401: codeUnauthenticated,
	403: codeUnauthenticated,
	404: codeUnimplemented,
	429: codeUnavailable,
	502: codeUnavailable,
	503: codeUnavailable,
	504: codeUnavailable,
}

type clientConnection struct {
	rawURL   string
	token    string
	access   sync.Mutex
	resolved string
}

func newClient(endpoint parsedEndpoint) *clientConnection {
	return &clientConnection{
		rawURL: endpoint.url,
		token:  endpoint.token,
	}
}

func decodeGRPCMessage(raw string) string {
	if raw == "" {
		return ""
	}
	unescaped, err := url.PathUnescape(raw)
	if err != nil {
		return raw
	}
	return unescaped
}

func wrapTransportError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*rpcError](err); ok {
		return err
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return &rpcError{code: codeCanceled, message: "the call was canceled"}
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		if errors.Is(urlErr.Err, context.Canceled) {
			return &rpcError{code: codeCanceled, message: "the call was canceled"}
		}
		return &rpcError{code: codeUnavailable, message: urlErr.Err.Error()}
	}
	return &rpcError{code: codeUnavailable, message: err.Error()}
}

func locateURL(ctx context.Context, rawURL string) (string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", wrapTransportError(ctx, err)
	}
	hostname := parsed.Hostname()
	if !strings.HasSuffix(strings.ToLower(hostname), ".local") {
		return rawURL, nil
	}
	resolveCtx, cancel := context.WithTimeout(ctx, resolveHostLimit)
	defer cancel()
	address, err := resolveHost(resolveCtx, hostname)
	if err != nil {
		return "", wrapTransportError(ctx, err)
	}
	if ctx.Err() != nil {
		return "", &rpcError{code: codeCanceled, message: "the call was canceled"}
	}
	if address == "" {
		return "", &rpcError{code: codeUnavailable, message: hostname + " isn't found on the local network"}
	}
	port := parsed.Port()
	if port != "" {
		parsed.Host = net.JoinHostPort(address, port)
	} else if strings.Contains(address, ":") {
		parsed.Host = "[" + address + "]"
	} else {
		parsed.Host = address
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

func (c *clientConnection) baseURL(ctx context.Context) (string, error) {
	c.access.Lock()
	cached := c.resolved
	c.access.Unlock()
	if cached != "" {
		return cached, nil
	}
	resolved, err := locateURL(ctx, c.rawURL)
	if err != nil {
		return "", err
	}
	c.access.Lock()
	if c.resolved == "" {
		c.resolved = resolved
	}
	resolved = c.resolved
	c.access.Unlock()
	return resolved, nil
}

func encodeFrame(msg proto.Message) ([]byte, error) {
	body, err := proto.Marshal(msg)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 5+len(body))
	out[0] = 0
	binary.BigEndian.PutUint32(out[1:5], uint32(len(body)))
	copy(out[5:], body)
	return out, nil
}

func parseTrailerMetadata(body []byte) map[string]string {
	headers := make(map[string]string)
	for line := range strings.SplitSeq(string(body), "\r\n") {
		key, val, ok := strings.Cut(line, ":")
		if ok && strings.TrimSpace(key) != "" {
			headers[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(val)
		}
	}
	return headers
}

func checkGRPCStatus(headers map[string]string) (bool, error) {
	raw, exists := headers["grpc-status"]
	if !exists {
		return false, nil
	}
	code, err := strconv.Atoi(raw)
	if err != nil || code != 0 {
		if err != nil {
			code = codeUnknown
		}
		return true, &rpcError{code: code, message: decodeGRPCMessage(headers["grpc-message"])}
	}
	return true, nil
}

func (c *clientConnection) requestHeaders() map[string]string {
	headers := map[string]string{
		"content-type":    grpcWebContentType,
		"x-grpc-web":      "1",
		"swipt-api-level": strconv.FormatInt(api.Level, 10),
	}
	if c.token != "" {
		headers["authorization"] = "Bearer " + c.token
	}
	return headers
}

type frameStream struct {
	pending []byte
}

type parsedFrame struct {
	isTrailers bool
	trailers   map[string]string
	body       []byte
}

func (f *frameStream) push(chunk []byte) ([]parsedFrame, error) {
	f.pending = append(f.pending, chunk...)
	var frames []parsedFrame
	for len(f.pending) >= 5 {
		length := binary.BigEndian.Uint32(f.pending[1:5])
		if length > largestRPCMessage {
			return nil, &rpcError{code: codeInternal, message: fmt.Sprintf("the server sent a message of %d bytes", length)}
		}
		if uint64(len(f.pending)) < 5+uint64(length) {
			break
		}
		flag := f.pending[0]
		body := f.pending[5 : 5+length]
		if flag&0x80 != 0 {
			frames = append(frames, parsedFrame{isTrailers: true, trailers: parseTrailerMetadata(body)})
		} else {
			frames = append(frames, parsedFrame{body: slices.Clone(body)})
		}
		f.pending = f.pending[5+length:]
	}
	return frames, nil
}

func (c *clientConnection) invokeStream(ctx context.Context, methodPath string, input proto.Message, onMessage func([]byte) error) error {
	base, err := c.baseURL(ctx)
	if err != nil {
		return err
	}
	payload, err := encodeFrame(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+methodPath, bytes.NewReader(payload))
	if err != nil {
		return wrapTransportError(ctx, err)
	}
	for k, v := range c.requestHeaders() {
		req.Header.Set(k, v)
	}
	resp, err := sharedHTTPClient.Do(req)
	if err != nil {
		return wrapTransportError(ctx, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		code, ok := httpStatusToRPC[resp.StatusCode]
		if !ok {
			code = codeUnknown
		}
		return &rpcError{code: code, message: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	}
	initialHeaders := make(map[string]string, len(resp.Header))
	for k, vals := range resp.Header {
		if len(vals) > 0 {
			initialHeaders[strings.ToLower(k)] = vals[0]
		}
	}
	if hasStatus, statusErr := checkGRPCStatus(initialHeaders); hasStatus {
		return statusErr
	}

	var reader frameStream
	ended := false
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			frames, frameErr := reader.push(buf[:n])
			if frameErr != nil {
				return frameErr
			}
			for _, frame := range frames {
				if frame.isTrailers {
					if _, statusErr := checkGRPCStatus(frame.trailers); statusErr != nil {
						return statusErr
					}
					ended = true
				} else if !ended {
					if cbErr := onMessage(frame.body); cbErr != nil {
						return cbErr
					}
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return wrapTransportError(ctx, readErr)
		}
	}
	if !ended {
		return &rpcError{code: codeUnavailable, message: "the response ended without a status"}
	}
	return nil
}

func invokeUnary[Resp any, PResp interface {
	*Resp
	proto.Message
}](ctx context.Context, client *clientConnection, methodPath string, input proto.Message) (PResp, error) {
	var found PResp
	err := client.invokeStream(ctx, methodPath, input, func(body []byte) error {
		if found == nil {
			msg := PResp(new(Resp))
			if unmarshalErr := proto.Unmarshal(body, msg); unmarshalErr != nil {
				return &rpcError{code: codeInternal, message: unmarshalErr.Error()}
			}
			found = msg
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if found == nil {
		return nil, &rpcError{code: codeInternal, message: "the server sent no response"}
	}
	return found, nil
}

func invokeServerStream[Resp any, PResp interface {
	*Resp
	proto.Message
}](ctx context.Context, client *clientConnection, methodPath string, input proto.Message, yield func(PResp) error) error {
	return client.invokeStream(ctx, methodPath, input, func(body []byte) error {
		msg := PResp(new(Resp))
		if err := proto.Unmarshal(body, msg); err != nil {
			return &rpcError{code: codeInternal, message: err.Error()}
		}
		return yield(msg)
	})
}

func invokeClientStream[Resp any, PResp interface {
	*Resp
	proto.Message
}](ctx context.Context, client *clientConnection, methodPath string, send func(push func(proto.Message) error) error) (PResp, error) {
	if ctx.Err() != nil {
		return nil, &rpcError{code: codeCanceled, message: "the call was canceled"}
	}
	base, err := client.baseURL(ctx)
	if err != nil {
		return nil, err
	}
	wsBase := "ws" + strings.TrimPrefix(base, "http")
	conn, _, err := websocket.Dial(ctx, wsBase+methodPath, &websocket.DialOptions{
		Subprotocols: []string{webSocketSubprotocol},
		HTTPClient:   sharedHTTPClient,
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, &rpcError{code: codeCanceled, message: "the call was canceled"}
		}
		return nil, &rpcError{code: codeUnavailable, message: "cannot connect to " + wsBase}
	}
	conn.SetReadLimit(largestRPCMessage + 1024)
	defer conn.CloseNow()

	var headerBuf strings.Builder
	for k, v := range client.requestHeaders() {
		headerBuf.WriteString(k)
		headerBuf.WriteString(": ")
		headerBuf.WriteString(v)
		headerBuf.WriteString("\r\n")
	}
	if err = conn.Write(ctx, websocket.MessageBinary, []byte(headerBuf.String())); err != nil {
		return nil, wrapTransportError(ctx, err)
	}

	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	sendErrCh := make(chan error, 1)
	go func() {
		err := send(func(msg proto.Message) error {
			encoded, encErr := encodeFrame(msg)
			if encErr != nil {
				return encErr
			}
			packet := make([]byte, 1+len(encoded))
			packet[0] = 0
			copy(packet[1:], encoded)
			return conn.Write(streamCtx, websocket.MessageBinary, packet)
		})
		if err == nil && streamCtx.Err() == nil {
			err = conn.Write(streamCtx, websocket.MessageBinary, []byte{1})
		}
		sendErrCh <- err
	}()

	var reader frameStream
	headersSeen := false
	var found PResp
	for {
		_, data, readErr := conn.Read(streamCtx)
		if readErr != nil {
			if ctx.Err() != nil {
				return nil, &rpcError{code: codeCanceled, message: "the call was canceled"}
			}
			select {
			case sendErr := <-sendErrCh:
				if sendErr != nil {
					return nil, wrapTransportError(ctx, sendErr)
				}
			default:
			}
			var closeErr websocket.CloseError
			if errors.As(readErr, &closeErr) && closeErr.Reason != "" {
				return nil, &rpcError{code: codeUnavailable, message: closeErr.Reason}
			}
			return nil, &rpcError{code: codeUnavailable, message: "the connection closed before the response"}
		}
		frames, frameErr := reader.push(data)
		if frameErr != nil {
			return nil, frameErr
		}
		for _, frame := range frames {
			if !frame.isTrailers {
				if found == nil {
					msg := PResp(new(Resp))
					if unmarshalErr := proto.Unmarshal(frame.body, msg); unmarshalErr != nil {
						return nil, &rpcError{code: codeInternal, message: unmarshalErr.Error()}
					}
					found = msg
				}
				continue
			}
			_, hasStatus := frame.trailers["grpc-status"]
			if headersSeen || hasStatus {
				if _, statusErr := checkGRPCStatus(frame.trailers); statusErr != nil {
					return nil, statusErr
				}
				_ = conn.Close(websocket.StatusNormalClosure, "")
				if found == nil {
					return nil, &rpcError{code: codeInternal, message: "the server sent no response"}
				}
				return found, nil
			}
			headersSeen = true
		}
	}
}

func isUnauthenticated(err error) bool {
	var rpc *rpcError
	return errors.As(err, &rpc) && rpc.code == codeUnauthenticated
}
