package desktop

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync/atomic"

	"github.com/coder/websocket"

	"github.com/linlay/agent-exec-proxy/internal/streamrelay"
)

var errRFB = errors.New("invalid or unsupported filtered RFB message")

// An unfiltered connection is only valid for control with explicit clipboard access.
func bridgeRFB(ctx context.Context, ws *websocket.Conn, server net.Conn, input, clipboard bool) error {
	if input && clipboard {
		return streamrelay.BridgeConn(ctx, ws, server)
	}
	client := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	closeBoth := func() { _ = server.Close(); _ = ws.CloseNow() }
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()
	var filter rfbFilter
	if err := filter.handshake(client, server); err != nil {
		return err
	}
	done := make(chan error, 2)
	go func() { done <- filter.serverMessages(client, server) }()
	go func() { done <- filter.clientMessages(server, client, input) }()
	err := <-done
	closeBoth()
	<-done
	return err
}

type rfbFilter struct{ pixelBytes atomic.Uint32 }

func relay(dst io.Writer, src io.Reader, n int64) error {
	_, err := io.CopyN(dst, src, n)
	return err
}

func forward(dst io.Writer, src io.Reader, b []byte) error {
	if _, err := io.ReadFull(src, b); err != nil {
		return err
	}
	_, err := dst.Write(b)
	return err
}

func supportedVersion(v string) bool {
	return v == "RFB 003.003\n" || v == "RFB 003.007\n" || v == "RFB 003.008\n"
}

// RFB 3.3 chooses the security type on the server. In 3.7 and 3.8
// the client selects one of the advertised types.
func (f *rfbFilter) handshake(client, server io.ReadWriter) error {
	var buf [24]byte
	if err := forward(client, server, buf[:12]); err != nil {
		return err
	}
	offered := string(buf[:12])
	if !supportedVersion(offered) {
		return errRFB
	}
	if _, err := io.ReadFull(client, buf[:12]); err != nil {
		return err
	}
	version := string(buf[:12])
	if version > offered || !supportedVersion(version) {
		return errRFB
	}
	if _, err := server.Write(buf[:12]); err != nil {
		return err
	}
	var security uint32
	switch version {
	case "RFB 003.003\n":
		if err := forward(client, server, buf[:4]); err != nil {
			return err
		}
		security = binary.BigEndian.Uint32(buf[:4])
	default:
		if err := forward(client, server, buf[:1]); err != nil {
			return err
		}
		if buf[0] == 0 {
			return errRFB
		}
		if err := relay(client, server, int64(buf[0])); err != nil {
			return err
		}
		if err := forward(server, client, buf[:1]); err != nil {
			return err
		}
		security = uint32(buf[0])
	}
	switch security {
	case 1:
	case 2:
		if err := relay(client, server, 16); err != nil {
			return err
		}
		if err := relay(server, client, 16); err != nil {
			return err
		}
	default:
		return errRFB
	}
	if security == 2 || version == "RFB 003.008\n" {
		if err := forward(client, server, buf[:4]); err != nil {
			return err
		}
		if binary.BigEndian.Uint32(buf[:4]) != 0 {
			return errRFB
		}
	}
	if err := relay(server, client, 1); err != nil {
		return err
	}
	if err := forward(client, server, buf[:]); err != nil {
		return err
	}
	if err := f.setFormat(buf[4]); err != nil {
		return err
	}
	return relay(client, server, int64(binary.BigEndian.Uint32(buf[20:])))
}

func (f *rfbFilter) setFormat(bits byte) error {
	if bits != 8 && bits != 16 && bits != 32 {
		return errRFB
	}
	f.pixelBytes.Store(uint32(bits / 8))
	return nil
}

// The signed extension form and oversize messages are rejected without allocation.
func dropCutText(src io.Reader) error {
	var hdr [7]byte
	if _, err := io.ReadFull(src, hdr[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(hdr[3:])
	if n > 4<<20 {
		return errRFB
	}
	return relay(io.Discard, src, int64(n))
}

func (f *rfbFilter) clientMessages(dst io.Writer, src io.Reader, input bool) error {
	var b [20]byte
	requested := false
	for {
		if _, err := io.ReadFull(src, b[:1]); err != nil {
			return err
		}
		n := 0
		switch b[0] {
		case 0:
			n = 20
		case 2:
			if _, err := io.ReadFull(src, b[1:4]); err != nil {
				return err
			}
			count := binary.BigEndian.Uint16(b[2:4])
			if count > 1024 {
				return errRFB
			}
			// Advertise only encodings whose boundaries the server filter can parse.
			list := []byte{2, 0, 0, 0}
			for range count {
				var e [4]byte
				if _, err := io.ReadFull(src, e[:]); err != nil {
					return err
				}
				switch int32(binary.BigEndian.Uint32(e[:])) {
				case 0, 1, 16, -223, -224:
					list = append(list, e[:]...)
				}
			}
			if len(list) == 4 {
				list = append(list, 0, 0, 0, 0)
			}
			binary.BigEndian.PutUint16(list[2:], uint16(len(list)/4-1))
			if _, err := dst.Write(list); err != nil {
				return err
			}
			continue
		case 3:
			n = 10
			requested = true
		case 4:
			n = 8
		case 5:
			n = 6
		case 6:
			if err := dropCutText(src); err != nil {
				return err
			}
			continue
		default:
			return errRFB
		}
		if _, err := io.ReadFull(src, b[1:n]); err != nil {
			return err
		}
		if b[0] == 0 {
			// A size change with updates in flight makes raw frame boundaries ambiguous.
			if requested && uint32(b[4]) != 8*f.pixelBytes.Load() {
				return errRFB
			}
			if err := f.setFormat(b[4]); err != nil {
				return err
			}
		}
		if !input && (b[0] == 4 || b[0] == 5) {
			continue
		}
		if _, err := dst.Write(b[:n]); err != nil {
			return err
		}
	}
}

func (f *rfbFilter) serverMessages(dst io.Writer, src io.Reader) error {
	var b [12]byte
	for {
		if _, err := io.ReadFull(src, b[:1]); err != nil {
			return err
		}
		switch b[0] {
		case 0:
			if _, err := io.ReadFull(src, b[1:4]); err != nil {
				return err
			}
			if _, err := dst.Write(b[:4]); err != nil {
				return err
			}
			count := binary.BigEndian.Uint16(b[2:4])
		rectangles:
			for range count {
				if err := forward(dst, src, b[:]); err != nil {
					return err
				}
				var size int64
				switch int32(binary.BigEndian.Uint32(b[8:])) {
				case 0:
					size = int64(binary.BigEndian.Uint16(b[4:6])) * int64(binary.BigEndian.Uint16(b[6:8])) * int64(f.pixelBytes.Load())
				case 1:
					size = 4
				case 16:
					if err := forward(dst, src, b[:4]); err != nil {
						return err
					}
					size = int64(binary.BigEndian.Uint32(b[:4]))
				case -223:
					continue
				case -224:
					break rectangles
				default:
					return errRFB
				}
				if err := relay(dst, src, size); err != nil {
					return err
				}
			}
		case 1:
			if _, err := io.ReadFull(src, b[1:6]); err != nil {
				return err
			}
			if _, err := dst.Write(b[:6]); err != nil {
				return err
			}
			if err := relay(dst, src, 6*int64(binary.BigEndian.Uint16(b[4:6]))); err != nil {
				return err
			}
		case 2:
			if _, err := dst.Write(b[:1]); err != nil {
				return err
			}
		case 3:
			if err := dropCutText(src); err != nil {
				return err
			}
		default:
			return errRFB
		}
	}
}
