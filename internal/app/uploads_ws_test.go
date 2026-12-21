package app

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func sendMaskedWSFrame(t *testing.T, w io.Writer, fin bool, opcode byte, payload []byte) {
	t.Helper()
	var head []byte
	b0 := opcode & 0x0F
	if fin {
		b0 |= 0x80
	}
	head = append(head, b0)
	n := len(payload)
	switch {
	case n < 126:
		head = append(head, 0x80|byte(n))
	case n <= 65535:
		head = append(head, 0x80|126, byte(n>>8), byte(n))
	default:
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		head = append(head, 0x80|127)
		head = append(head, ext[:]...)
	}
	mask := [4]byte{0x37, 0xfa, 0x21, 0x3d}
	head = append(head, mask[:]...)
	masked := make([]byte, len(payload))
	for i, b := range payload {
		masked[i] = b ^ mask[i&3]
	}
	if _, err := w.Write(head); err != nil {
		t.Fatalf("write ws header: %v", err)
	}
	if _, err := w.Write(masked); err != nil {
		t.Fatalf("write ws payload: %v", err)
	}
}

func readServerWSFrame(t *testing.T, r *bufio.Reader) (byte, []byte) {
	t.Helper()
	fin, opcode, masked, length, err := readWSFrameHeader(r)
	if err != nil {
		t.Fatalf("read server frame header: %v", err)
	}
	if !fin || masked {
		t.Fatalf("unexpected server frame flags: fin=%v masked=%v", fin, masked)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		t.Fatalf("read server frame payload: %v", err)
	}
	return opcode, payload
}

func TestWebSocketMultiStreamParallelUpload(t *testing.T) {
	root := t.TempDir()
	handler, err := NewServer(Config{
		ListenAddr:         ":0",
		StorageRoot:        root,
		HostPathPrefix:     "/host/data",
		Password:           "ws-pass",
		MaxUploadSize:      10 * 1024 * 1024,
		MaxPreviewSize:     2 * 1024 * 1024,
		UploadChunkSize:    2 * 1024 * 1024,
		STUNTransferDomain: "macfiles.example.com",
		STUNWebhookToken:   "webhook-secret",
		TransferSigningKey: "signing-secret-key-123456",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(handler)
	defer ts.Close()

	// Login as admin to create an upload task.
	cookies := loginTestUser(t, handler, "admin", "ws-pass")
	totalSize := 600 * 1024
	expected := make([]byte, totalSize)
	if _, err := rand.Read(expected); err != nil {
		t.Fatal(err)
	}

	createRes := doJSONRequest(t, handler, http.MethodPost, "/api/uploads", map[string]any{
		"directory": "",
		"name":      "parallel-ws.bin",
		"size":      totalSize,
	}, cookies)
	if createRes.Code != http.StatusCreated {
		t.Fatalf("create upload status=%d body=%s", createRes.Code, createRes.Body.String())
	}
	var created uploadStatus
	if err := json.Unmarshal(createRes.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.TransferToken == "" {
		t.Fatalf("expected transferToken in uploadStatus")
	}

	parsedURL, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}

	// Split into 6 chunks of 100 KiB and upload across 4 parallel raw TCP WebSocket connections
	// out of order, including fragmented frames + interleaved Ping!
	chunkSize := 100 * 1024
	chunkIndices := []int{5, 2, 0, 4, 1, 3}
	var wg sync.WaitGroup
	indexCh := make(chan int, len(chunkIndices))
	for _, idx := range chunkIndices {
		indexCh <- idx
	}
	close(indexCh)

	completedSeen := make(chan bool, 4)

	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func(wIdx int) {
			defer wg.Done()
			conn, err := net.Dial("tcp", parsedURL.Host)
			if err != nil {
				t.Errorf("dial ws: %v", err)
				return
			}
			defer conn.Close()

			req := "GET /api/uploads/" + created.ID + "/ws?transfer_token=" + url.QueryEscape(created.TransferToken) + " HTTP/1.1\r\n" +
				"Host: " + parsedURL.Host + "\r\n" +
				"Origin: https://macfiles.example.com\r\n" +
				"Upgrade: websocket\r\n" +
				"Connection: Upgrade\r\n" +
				"Sec-WebSocket-Version: 13\r\n" +
				"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n"
			if _, err := conn.Write([]byte(req)); err != nil {
				t.Errorf("write handshake: %v", err)
				return
			}
			br := bufio.NewReader(conn)
			resp, err := http.ReadResponse(br, nil)
			if err != nil {
				t.Errorf("read handshake: %v", err)
				return
			}
			if resp.StatusCode != http.StatusSwitchingProtocols {
				t.Errorf("expected 101, got %d", resp.StatusCode)
				return
			}

			for idx := range indexCh {
				start := idx * chunkSize
				data := expected[start : start+chunkSize]
				msg := make([]byte, 16+len(data))
				binary.BigEndian.PutUint64(msg[0:8], uint64(start))
				binary.BigEndian.PutUint64(msg[8:16], uint64(len(data)))
				copy(msg[16:], data)

				if wIdx == 0 {
					// Test fragmented binary message with an interleaved Ping frame!
					half := len(msg) / 2
					sendMaskedWSFrame(t, conn, false, wsOpcodeBinary, msg[:half])
					sendMaskedWSFrame(t, conn, true, wsOpcodePing, []byte("ping"))
					sendMaskedWSFrame(t, conn, true, wsOpcodeContinuation, msg[half:])
				} else {
					sendMaskedWSFrame(t, conn, true, wsOpcodeBinary, msg)
				}

				for {
					op, payload := readServerWSFrame(t, br)
					if op == wsOpcodePong {
						continue
					}
					if op != wsOpcodeText {
						t.Errorf("unexpected opcode %d", op)
						return
					}
					var ack wsChunkAck
					if err := json.Unmarshal(payload, &ack); err != nil {
						t.Errorf("unmarshal ack: %v", err)
						return
					}
					if ack.Type != "ack" || ack.Error != "" {
						t.Errorf("unexpected ack: %+v", ack)
						return
					}
					if ack.Completed {
						completedSeen <- true
					}
					break
				}
			}
		}(worker)
	}
	wg.Wait()
	close(completedSeen)

	if len(completedSeen) == 0 {
		t.Fatalf("expected at least one worker to receive Completed=true")
	}

	saved, err := os.ReadFile(filepath.Join(root, "parallel-ws.bin"))
	if err != nil {
		t.Fatalf("read completed file: %v", err)
	}
	if !bytes.Equal(saved, expected) {
		t.Fatalf("completed file bytes mismatch!")
	}
}
