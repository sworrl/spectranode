package main

import (
	"encoding/binary"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// spectrumFeed relays the scanner's spectrum WebSocket to the browser as a
// plain streamed HTTP response. Browsers speak WebSockets to Caddy over
// HTTP/2 (RFC 8441), and that path stalls every other request on the same
// connection; a long-lived fetch() stream multiplexes cleanly.
//
// Each message is framed as: 1 byte kind (0 = JSON header text, 1 = binary
// spectrum row as the scanner sends it, 2 = hello), 4 bytes little-endian
// length, body.
func spectrumFeed(scannerURL string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		fl, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		u, err := url.Parse(scannerURL)
		if err != nil {
			http.Error(w, "bad SCANNER_URL", http.StatusInternalServerError)
			return
		}
		u.Scheme = strings.Replace(u.Scheme, "http", "ws", 1)
		u.Path = "/api/spectrum/stream"
		u.RawQuery = r.URL.RawQuery
		d := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
		c, resp, err := d.DialContext(r.Context(), u.String(), nil)
		if err != nil {
			code := http.StatusBadGateway
			if resp != nil && resp.StatusCode >= 400 && resp.StatusCode < 500 {
				code = resp.StatusCode
			}
			http.Error(w, "scanner spectrum stream: "+err.Error(), code)
			return
		}
		defer c.Close()
		go func() {
			<-r.Context().Done()
			c.Close()
		}()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		// A hello frame, padded past Caddy's 512-byte encode sniffing so the
		// headers reach the browser before the first spectrum does.
		hello := []byte(`{"type":"hello","pad":"` + strings.Repeat(" ", 600) + `"}`)
		var hdr [5]byte
		hdr[0] = 2
		binary.LittleEndian.PutUint32(hdr[1:], uint32(len(hello)))
		w.Write(hdr[:])
		w.Write(hello)
		fl.Flush()
		for {
			c.SetReadDeadline(time.Now().Add(60 * time.Second))
			mt, msg, err := c.ReadMessage()
			if err != nil {
				return
			}
			hdr[0] = 1
			if mt == websocket.TextMessage {
				hdr[0] = 0
			}
			binary.LittleEndian.PutUint32(hdr[1:], uint32(len(msg)))
			if _, err := w.Write(hdr[:]); err != nil {
				return
			}
			if _, err := w.Write(msg); err != nil {
				return
			}
			fl.Flush()
		}
	}
}
