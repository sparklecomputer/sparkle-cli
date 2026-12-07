package apitest

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Half a second of audio at 48 kHz.
const heardBytes = 48000

// audioSocket speaks the API's audio protocol over the part of WebSocket it needs. Once it has had half
// a second of audio that isn't silent, it has heard one sentence.
func (s *Server) audioSocket(w http.ResponseWriter, r *http.Request) {
	conn, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() { _ = conn.Close() }()
	accept := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	_, _ = fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(accept[:]))

	sendFrame(conn, 1, object{"type": "ready"})
	heard := 0
	for {
		opcode, payload, err := readFrame(buffered.Reader)
		switch {
		case err != nil:
			return
		case opcode == 2:
			if strings.Trim(string(payload), "\x00") == "" {
				continue
			}
			before := heard
			heard += len(payload)
			if before < heardBytes && heard >= heardBytes {
				s.hear(conn, strings.Split(r.URL.Path, "/")[4])
			}
		case opcode == 1 && strings.Contains(string(payload), `"stop"`):
			sendFrame(conn, 1, object{"type": "closed"})
			// Close code 1000.
			_, _ = conn.Write([]byte{0x88, 2, 0x03, 0xe8})
		}
	}
}

func (s *Server) hear(w io.Writer, id string) {
	const text = "I'll send the notes tonight."
	sendFrame(w, 1, object{"type": "turn", "turn": object{
		"id": "a1", "speaker": object{"key": "local", "name": nil}, "text": text, "start_s": 0.5, "end_s": 2,
	}})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.say(id, []turn{{ID: "a1", Speaker: "local", End: 2, Text: text}})
}

// sendFrame sends a message short enough for a 16-bit length, which a browser refuses for one that
// fits in 7 bits.
func sendFrame(w io.Writer, opcode byte, message object) {
	b, _ := json.Marshal(message)
	header := []byte{0x80 | opcode, byte(len(b))}
	if len(b) > 125 {
		header = binary.BigEndian.AppendUint16([]byte{0x80 | opcode, 126}, uint16(len(b)))
	}
	_, _ = w.Write(append(header, b...))
}

// readFrame reads a frame from a browser, which masks every one.
func readFrame(r *bufio.Reader) (opcode byte, payload []byte, err error) {
	header := make([]byte, 2)
	if _, err := io.ReadFull(r, header); err != nil {
		return 0, nil, err
	}
	length := int(header[1] & 0x7f)
	if length == 126 {
		extended := make([]byte, 2)
		if _, err := io.ReadFull(r, extended); err != nil {
			return 0, nil, err
		}
		length = int(binary.BigEndian.Uint16(extended))
	}
	masked := make([]byte, 4+length)
	if _, err := io.ReadFull(r, masked); err != nil {
		return 0, nil, err
	}
	payload = masked[4:]
	for i := range payload {
		payload[i] ^= masked[i%4]
	}
	return header[0] & 0xf, payload, nil
}
