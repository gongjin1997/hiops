// Package listener checks TCP listener ownership in a single process's procfs directory.
package listener

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"io/fs"
	"strconv"
	"strings"
)

// Owns requires the same descriptor to reference the listening socket before
// and after a complete read of the corresponding network namespace table.
func Owns(ctx context.Context, proc fs.FS, port int) bool {
	if ctx.Err() != nil || port < 1 || port > 65535 {
		return false
	}
	sockets := processSockets(ctx, proc)
	if len(sockets) == 0 {
		return false
	}
	for _, name := range []string{"net/tcp", "net/tcp6"} {
		if ctx.Err() != nil {
			return false
		}
		table, err := proc.Open(name)
		if err != nil {
			continue
		}
		matches := scanTable(ctx, table, port, sockets)
		if table.Close() != nil {
			continue
		}
		for inode, paths := range matches {
			for _, path := range paths {
				if ctx.Err() != nil {
					return false
				}
				if socketInode(proc, path) == inode {
					return ctx.Err() == nil
				}
			}
		}
	}
	return false
}

// Keep the existing 32 batches of 128 descriptors as the bound on both
// the process snapshot and the set of possible matches in either table.
func processSockets(ctx context.Context, proc fs.FS) map[uint64][]string {
	dir, err := proc.Open("fd")
	if err != nil {
		return nil
	}
	defer dir.Close()
	entries, ok := dir.(fs.ReadDirFile)
	if !ok {
		return nil
	}
	sockets := make(map[uint64][]string)
	for range 32 {
		if ctx.Err() != nil {
			return nil
		}
		batch, err := entries.ReadDir(128)
		if err != nil && err != io.EOF {
			return nil
		}
		for _, entry := range batch {
			if ctx.Err() != nil {
				return nil
			}
			path := "fd/" + entry.Name()
			if inode := socketInode(proc, path); inode != 0 {
				sockets[inode] = append(sockets[inode], path)
			}
		}
		if err == io.EOF {
			break
		}
	}
	return sockets
}

func socketInode(proc fs.FS, path string) uint64 {
	target, err := fs.ReadLink(proc, path)
	id, socket := strings.CutPrefix(target, "socket:[")
	id, closed := strings.CutSuffix(id, "]")
	if err != nil || !socket || !closed {
		return 0
	}
	inode, err := strconv.ParseUint(id, 10, 64)
	if err != nil {
		return 0
	}
	return inode
}

func scanTable(ctx context.Context, table io.Reader, port int, sockets map[uint64][]string) map[uint64][]string {
	rows := bufio.NewReaderSize(table, bufio.MaxScanTokenSize)
	matches := make(map[uint64][]string)
	for ctx.Err() == nil {
		line, err := rows.ReadSlice('\n')
		// A partial final line, an oversized line or a read error invalidates
		// even earlier hits in this table. The other family is independent.
		if err == io.EOF && len(line) == 0 {
			return matches
		}
		if err != nil {
			return nil
		}
		var fields [10][]byte
		n := 0
		for field := range bytes.FieldsSeq(line) {
			fields[n] = field
			n++
			if n == len(fields) {
				break
			}
		}
		if n < len(fields) {
			return nil
		}
		if string(fields[3]) != "0A" {
			continue
		}
		_, hexPort, ok := bytes.Cut(fields[1], []byte(":"))
		value, err := strconv.ParseUint(string(hexPort), 16, 16)
		if !ok || err != nil || int(value) != port {
			continue
		}
		inode, err := strconv.ParseUint(string(fields[9]), 10, 64)
		if paths := sockets[inode]; err == nil && len(paths) != 0 {
			matches[inode] = paths
		}
	}
	return nil
}
