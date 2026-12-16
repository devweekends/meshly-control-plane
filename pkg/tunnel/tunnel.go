// Package tunnel holds what the control plane and the agent share for the
// agent's own tunnel (decision 0020): a WebSocket seen as a net.Conn, the yamux
// settings both ends use, the one-line handshake that opens a stream, and the
// framing of terminal streams.
//
// The tunnel is one outgoing WebSocket from the agent to the control plane
// (proto.TunnelPath), with yamux on top: the control plane opens a stream for
// each terminal or SSH session. Unlike a Piko tunnel it has no token that
// expires while it is open, so a session lasts as long as the connection.
package tunnel

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/andydunstall/yamux"
	"github.com/gorilla/websocket"
)

// Yamux is the session configuration on both ends. Keepalives every 20 s keep
// nginx and Cloudflare from closing an idle connection, and a slow home uplink
// gets 30 s before a stuck write ends the session (yamux's 10 s default would
// drop it during an upload burst).
func Yamux() *yamux.Config {
	c := yamux.DefaultConfig()
	c.KeepAliveInterval = 20 * time.Second
	c.ConnectionWriteTimeout = 30 * time.Second
	c.StreamOpenTimeout = 30 * time.Second
	c.LogOutput = io.Discard
	return c
}

// Conn makes a WebSocket a byte stream: what is written goes as binary
// messages, and reads run across message boundaries.
func Conn(ws *websocket.Conn) net.Conn { return &wsConn{ws: ws} }

type wsConn struct {
	ws  *websocket.Conn
	r   io.Reader
	rmu sync.Mutex
	wmu sync.Mutex
}

func (c *wsConn) Read(p []byte) (int, error) {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	for {
		if c.r == nil {
			t, r, err := c.ws.NextReader()
			if err != nil {
				return 0, err
			}
			if t != websocket.BinaryMessage && t != websocket.TextMessage {
				continue
			}
			c.r = r
		}
		n, err := c.r.Read(p)
		if errors.Is(err, io.EOF) {
			c.r = nil
			if n > 0 {
				return n, nil
			}
			continue
		}
		return n, err
	}
}

func (c *wsConn) Write(p []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if err := c.ws.WriteMessage(websocket.BinaryMessage, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *wsConn) Close() error                       { return c.ws.Close() }
func (c *wsConn) LocalAddr() net.Addr                { return c.ws.LocalAddr() }
func (c *wsConn) RemoteAddr() net.Addr               { return c.ws.RemoteAddr() }
func (c *wsConn) SetReadDeadline(t time.Time) error  { return c.ws.SetReadDeadline(t) }
func (c *wsConn) SetWriteDeadline(t time.Time) error { return c.ws.SetWriteDeadline(t) }
func (c *wsConn) SetDeadline(t time.Time) error {
	c.ws.SetReadDeadline(t)
	return c.ws.SetWriteDeadline(t)
}

// maxLine is the longest handshake line either end accepts.
const maxLine = 8 << 10

// WriteLine sends v as one JSON line.
func WriteLine(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// ReadLine reads one JSON line into v. It reads a byte at a time, so nothing
// after the line (the session's first bytes) is taken from r.
func ReadLine(r io.Reader, v any) error {
	var buf bytes.Buffer
	b := make([]byte, 1)
	for {
		if _, err := io.ReadFull(r, b); err != nil {
			return err
		}
		if b[0] == '\n' {
			break
		}
		if buf.Len() >= maxLine {
			return errors.New("tunnel: handshake line too long")
		}
		buf.WriteByte(b[0])
	}
	return json.Unmarshal(buf.Bytes(), v)
}

// MaxFrame is the largest terminal frame either end accepts.
const MaxFrame = 1 << 20

// WriteFrame sends one terminal frame on a stream: its length (4 bytes, big
// endian, the type byte included), its type, its payload.
func WriteFrame(w io.Writer, typ byte, payload []byte) error {
	buf := make([]byte, 5+len(payload))
	binary.BigEndian.PutUint32(buf, uint32(1+len(payload)))
	buf[4] = typ
	copy(buf[5:], payload)
	_, err := w.Write(buf)
	return err
}

// ReadFrame reads one terminal frame from a stream.
func ReadFrame(r io.Reader) (typ byte, payload []byte, err error) {
	var hdr [4]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || n > MaxFrame {
		return 0, nil, fmt.Errorf("tunnel: frame of %d bytes", n)
	}
	buf := make([]byte, n)
	if _, err = io.ReadFull(r, buf); err != nil {
		return 0, nil, err
	}
	return buf[0], buf[1:], nil
}

// Size is a terminal's size, the payload of a resize frame.
type Size struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

// Clamp keeps a size within what a terminal can be.
func (s Size) Clamp() Size {
	s.Cols, s.Rows = min(max(s.Cols, 10), 1000), min(max(s.Rows, 2), 500)
	return s
}
