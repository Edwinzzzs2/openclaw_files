package app

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	wsGUID               = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsChunkHeaderSize    = 16
	wsReadIdleTimeout    = 45 * time.Second
	wsWriteTimeout       = 15 * time.Second
	wsMaxControlPayload  = 125
	wsOpcodeContinuation = 0x0
	wsOpcodeText         = 0x1
	wsOpcodeBinary       = 0x2
	wsOpcodeClose        = 0x8
	wsOpcodePing         = 0x9
	wsOpcodePong         = 0xA
)

type wsChunkAck struct {
	Type          string       `json:"type"`
	AckOffset     int64        `json:"ackOffset,omitempty"`
	AckLength     int64        `json:"ackLength,omitempty"`
	Offset        int64        `json:"offset,omitempty"`
	UploadedBytes int64        `json:"uploadedBytes,omitempty"`
	Completed     bool         `json:"completed,omitempty"`
	File          *recentEntry `json:"file,omitempty"`
	Error         string       `json:"error,omitempty"`
}

func (s *Server) handleUploadWebSocket(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validUploadID(id) {
		writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
		return
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if !validWebSocketOrigin(origin, r.Host) {
			writeError(w, http.StatusForbidden, errors.New("跨域来源无效"))
			return
		}
	}
	if !headerContainsToken(r.Header, "Connection", "Upgrade") ||
		!strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		writeError(w, http.StatusBadRequest, errors.New("需要 WebSocket Upgrade 请求"))
		return
	}
	if strings.TrimSpace(r.Header.Get("Sec-WebSocket-Version")) != "13" {
		w.Header().Set("Sec-WebSocket-Version", "13")
		writeError(w, http.StatusUpgradeRequired, errors.New("不支持的 WebSocket 版本"))
		return
	}
	wsKey := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if wsKey == "" {
		writeError(w, http.StatusBadRequest, errors.New("缺少 Sec-WebSocket-Key"))
		return
	}

	unlock := s.uploads.lock(id)
	metadata, err := s.uploads.load(id)
	unlock()
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
			return
		}
		writeError(w, http.StatusInternalServerError, errors.New("无法读取上传任务"))
		return
	}
	if !s.canAccessUpload(r, metadata) {
		writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
		return
	}

	partFile, err := os.OpenFile(s.uploads.partPath(id), os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
			return
		}
		writeError(w, http.StatusInternalServerError, errors.New("无法打开临时上传文件"))
		return
	}

	rc := http.NewResponseController(w)
	conn, bufrw, err := rc.Hijack()
	if err != nil {
		_ = partFile.Close()
		writeError(w, http.StatusInternalServerError, errors.New("无法升级 WebSocket 连接"))
		return
	}
	defer func() {
		_ = partFile.Close()
		_ = conn.Close()
	}()

	if tcpConn, ok := conn.(*net.TCPConn); ok {
		_ = tcpConn.SetNoDelay(true)
	}

	accept := computeWebSocketAccept(wsKey)
	handshake := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	_ = conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	if _, err := bufrw.WriteString(handshake); err != nil {
		return
	}
	if err := bufrw.Flush(); err != nil {
		return
	}

	started := time.Now()
	var chunksHandled int
	var bytesHandled int64
	defer func() {
		if chunksHandled > 0 {
			log.Printf(
				"WS /api/uploads/%s chunks=%d bytes=%d duration=%s",
				id,
				chunksHandled,
				bytesHandled,
				time.Since(started).Round(time.Millisecond),
			)
		}
	}()

	var writeMu sync.Mutex
	sendFrame := func(opcode byte, payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
		return writeWSServerFrame(bufrw.Writer, opcode, payload)
	}
	sendJSON := func(ack wsChunkAck) error {
		encoded, err := json.Marshal(ack)
		if err != nil {
			return err
		}
		return sendFrame(wsOpcodeText, encoded)
	}

	scratch := make([]byte, 128*1024)
	var (
		inBinaryMsg   bool
		headerBuf     [wsChunkHeaderSize]byte
		headerFilled  int
		chunkOffset   int64
		chunkLength   int64
		chunkWritten  int64
		fileTotalSize = metadata.Size
		maxChunkSize  = s.uploads.chunkSize
	)

	resetMsg := func() {
		inBinaryMsg = false
		headerFilled = 0
		chunkOffset = 0
		chunkLength = 0
		chunkWritten = 0
	}

	for {
		_ = conn.SetReadDeadline(time.Now().Add(wsReadIdleTimeout))
		fin, opcode, masked, payloadLen, err := readWSFrameHeader(bufrw.Reader)
		if err != nil {
			return
		}
		if !masked {
			// RFC 6455 requires all client-to-server frames to be masked.
			_ = sendFrame(wsOpcodeClose, nil)
			return
		}
		var maskKey [4]byte
		if _, err := io.ReadFull(bufrw.Reader, maskKey[:]); err != nil {
			return
		}

		// Control frames (Close, Ping, Pong) may arrive at any time, even between fragments.
		if opcode >= 0x8 {
			if !fin || payloadLen > wsMaxControlPayload {
				_ = sendFrame(wsOpcodeClose, nil)
				return
			}
			ctrl := make([]byte, payloadLen)
			if _, err := io.ReadFull(bufrw.Reader, ctrl); err != nil {
				return
			}
			unmaskWSBytes(ctrl, maskKey, 0)
			switch opcode {
			case wsOpcodePing:
				if err := sendFrame(wsOpcodePong, ctrl); err != nil {
					return
				}
			case wsOpcodePong:
				// No-op.
			case wsOpcodeClose:
				_ = sendFrame(wsOpcodeClose, nil)
				return
			default:
				_ = sendFrame(wsOpcodeClose, nil)
				return
			}
			continue
		}

		switch opcode {
		case wsOpcodeBinary:
			if inBinaryMsg {
				_ = sendFrame(wsOpcodeClose, nil)
				return
			}
			inBinaryMsg = true
			headerFilled = 0
			chunkWritten = 0
		case wsOpcodeContinuation:
			if !inBinaryMsg {
				_ = sendFrame(wsOpcodeClose, nil)
				return
			}
		case wsOpcodeText:
			// Discard or handle text keepalive messages cleanly.
			if inBinaryMsg || payloadLen > 4096 {
				_ = sendFrame(wsOpcodeClose, nil)
				return
			}
			txt := make([]byte, payloadLen)
			if _, err := io.ReadFull(bufrw.Reader, txt); err != nil {
				return
			}
			continue
		default:
			_ = sendFrame(wsOpcodeClose, nil)
			return
		}

		// Stream this frame's payload directly into headerBuf and then partFile.WriteAt.
		var frameRead int64
		for frameRead < payloadLen {
			_ = conn.SetReadDeadline(time.Now().Add(wsReadIdleTimeout))
			toRead := int64(len(scratch))
			if remaining := payloadLen - frameRead; remaining < toRead {
				toRead = remaining
			}
			buf := scratch[:toRead]
			n, readErr := io.ReadFull(bufrw.Reader, buf)
			if n > 0 {
				unmaskWSBytes(buf[:n], maskKey, int(frameRead&3))
				frameRead += int64(n)
				data := buf[:n]

				if headerFilled < wsChunkHeaderSize {
					need := wsChunkHeaderSize - headerFilled
					if need > len(data) {
						need = len(data)
					}
					copy(headerBuf[headerFilled:headerFilled+need], data[:need])
					headerFilled += need
					data = data[need:]

					if headerFilled == wsChunkHeaderSize {
						rawOffset := binary.BigEndian.Uint64(headerBuf[0:8])
						rawLength := binary.BigEndian.Uint64(headerBuf[8:16])
						if rawOffset > uint64(fileTotalSize) ||
							rawLength == 0 ||
							rawLength > uint64(maxChunkSize) ||
							rawOffset+rawLength > uint64(fileTotalSize) {
							_ = sendJSON(wsChunkAck{Type: "error", Error: "上传分块范围无效"})
							return
						}
						chunkOffset = int64(rawOffset)
						chunkLength = int64(rawLength)
					}
				}

				if len(data) > 0 {
					if chunkWritten+int64(len(data)) > chunkLength {
						_ = sendJSON(wsChunkAck{Type: "error", Error: "上传分块长度超出声明值"})
						return
					}
					wn, writeErr := partFile.WriteAt(data, chunkOffset+chunkWritten)
					chunkWritten += int64(wn)
					if writeErr != nil || wn != len(data) {
						_ = sendJSON(wsChunkAck{Type: "error", Error: "写入临时文件失败"})
						return
					}
				}
			}
			if readErr != nil {
				return
			}
		}

		if fin {
			if headerFilled < wsChunkHeaderSize || chunkWritten != chunkLength {
				_ = sendJSON(wsChunkAck{Type: "error", Error: "上传分块不完整"})
				return
			}
			ack, commitErr := s.commitUploadedChunk(r, id, chunkOffset, chunkLength)
			if commitErr != nil {
				_ = sendJSON(wsChunkAck{Type: "error", Error: commitErr.Error()})
				return
			}
			chunksHandled++
			bytesHandled += chunkLength
			resetMsg()
			if err := sendJSON(ack); err != nil {
				return
			}
			if ack.Completed {
				return
			}
		}
	}
}

func (s *Server) commitUploadedChunk(r *http.Request, id string, offset, length int64) (wsChunkAck, error) {
	unlock := s.uploads.lock(id)
	defer unlock()

	metadata, err := s.uploads.load(id)
	if err != nil {
		if os.IsNotExist(err) {
			return wsChunkAck{
				Type:      "ack",
				AckOffset: offset,
				AckLength: length,
				Completed: true,
			}, nil
		}
		return wsChunkAck{}, errors.New("无法读取上传任务")
	}

	if len(metadata.Ranges) == 0 && metadata.Offset > 0 {
		metadata.Ranges = []uploadRange{{Start: 0, End: metadata.Offset}}
	}
	metadata.Ranges = mergeUploadRange(metadata.Ranges, offset, offset+length)
	metadata.Offset, metadata.UploadedBytes = uploadProgressFromRanges(metadata.Ranges)
	metadata.UpdatedAt = time.Now().UTC()
	if err := s.uploads.save(metadata); err != nil {
		return wsChunkAck{}, errors.New("无法保存上传进度")
	}

	ack := wsChunkAck{
		Type:          "ack",
		AckOffset:     offset,
		AckLength:     length,
		Offset:        metadata.Offset,
		UploadedBytes: metadata.UploadedBytes,
	}
	if metadata.Offset == metadata.Size {
		if err := syncFile(s.uploads.partPath(id)); err != nil {
			return wsChunkAck{}, errors.New("上传完成但刷盘失败")
		}
		completedFile, err := s.completeAuditedUpload(r, metadata)
		if err != nil {
			return wsChunkAck{}, errors.New("上传完成但文件落盘失败")
		}
		ack.Completed = true
		ack.File = &completedFile
	}
	return ack, nil
}

func computeWebSocketAccept(key string) string {
	sum := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func headerContainsToken(h http.Header, key, token string) bool {
	for _, v := range h.Values(key) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

func validWebSocketOrigin(origin, requestHost string) bool {
	if validTransferOrigin(origin) {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" {
		return false
	}
	return strings.EqualFold(parsed.Host, requestHost)
}

func readWSFrameHeader(r *bufio.Reader) (fin bool, opcode byte, masked bool, length int64, err error) {
	var head [2]byte
	if _, err = io.ReadFull(r, head[:]); err != nil {
		return
	}
	fin = (head[0] & 0x80) != 0
	if (head[0] & 0x70) != 0 {
		err = fmt.Errorf("unexpected RSV bits")
		return
	}
	opcode = head[0] & 0x0F
	masked = (head[1] & 0x80) != 0
	lenCode := head[1] & 0x7F
	switch lenCode {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(r, ext[:]); err != nil {
			return
		}
		length = int64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(r, ext[:]); err != nil {
			return
		}
		raw := binary.BigEndian.Uint64(ext[:])
		if raw > (1 << 62) {
			err = fmt.Errorf("frame too large")
			return
		}
		length = int64(raw)
	default:
		length = int64(lenCode)
	}
	return
}

func writeWSServerFrame(w *bufio.Writer, opcode byte, payload []byte) error {
	var header [10]byte
	header[0] = 0x80 | (opcode & 0x0F)
	n := len(payload)
	headerLen := 2
	switch {
	case n < 126:
		header[1] = byte(n)
	case n <= 65535:
		header[1] = 126
		binary.BigEndian.PutUint16(header[2:4], uint16(n))
		headerLen = 4
	default:
		header[1] = 127
		binary.BigEndian.PutUint64(header[2:10], uint64(n))
		headerLen = 10
	}
	if _, err := w.Write(header[:headerLen]); err != nil {
		return err
	}
	if n > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return w.Flush()
}

func unmaskWSBytes(buf []byte, mask [4]byte, offset int) {
	i := 0
	for ; i < len(buf) && ((offset+i)&3) != 0; i++ {
		buf[i] ^= mask[(offset+i)&3]
	}
	for ; i+8 <= len(buf); i += 8 {
		buf[i] ^= mask[0]
		buf[i+1] ^= mask[1]
		buf[i+2] ^= mask[2]
		buf[i+3] ^= mask[3]
		buf[i+4] ^= mask[0]
		buf[i+5] ^= mask[1]
		buf[i+6] ^= mask[2]
		buf[i+7] ^= mask[3]
	}
	for ; i < len(buf); i++ {
		buf[i] ^= mask[(offset+i)&3]
	}
}
