package backup

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"

	"github.com/klauspost/compress/zstd"

	"github.com/aaronburt/pve-offsite/internal/proxmox"
)

const largestWindow = 128 << 20

var openings = map[string]struct {
	offset int
	text   string
}{
	proxmox.VM:        {0, "VMA\x00"},
	proxmox.Container: {257, "ustar"},
}

type meter struct {
	ctx    context.Context
	source io.Reader
	hash   hash.Hash
	bytes  int64
}

func (m *meter) Read(buffer []byte) (int, error) {
	if err := m.ctx.Err(); err != nil {
		return 0, err
	}
	count, err := m.source.Read(buffer)
	m.hash.Write(buffer[:count])
	m.bytes += int64(count)
	return count, err
}

func inspect(ctx context.Context, path string, size int64, kind string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	read := &meter{ctx: ctx, source: file, hash: sha256.New()}
	compressed := bufio.NewReaderSize(read, 1<<20)
	start, _ := compressed.Peek(zstd.HeaderMaxSize)
	var header zstd.Header
	if err := header.Decode(start); err != nil {
		return "", fmt.Errorf("it is not a zstd file: %w", err)
	}
	if !header.HasCheckSum {
		return "", errors.New("it has no zstd checksum, so damage could go unnoticed")
	}
	content, err := zstd.NewReader(compressed, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(largestWindow))
	if err != nil {
		return "", err
	}
	defer content.Close()
	opening := openings[kind]
	beginning := make([]byte, opening.offset+len(opening.text))
	if _, err := io.ReadFull(content, beginning); err != nil {
		return "", fmt.Errorf("it can't be unpacked: %w", err)
	}
	if !bytes.HasSuffix(beginning, []byte(opening.text)) {
		return "", errors.New("it does not start like a Proxmox backup")
	}
	if _, err := io.Copy(io.Discard, content); err != nil {
		return "", fmt.Errorf("it can't be unpacked: %w", err)
	}
	if _, err := io.Copy(io.Discard, compressed); err != nil {
		return "", err
	}
	if read.bytes != size {
		return "", fmt.Errorf("it changed while being read: %d bytes instead of %d", read.bytes, size)
	}
	return hex.EncodeToString(read.hash.Sum(nil)), nil
}
