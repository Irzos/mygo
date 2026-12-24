package main

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

// Compress only the regular files already selected for the embed overlay.
// Never rewrite frontendDist: it may also be the output for a web release.
func packFrontend(files map[string]string, root, work string) (map[string]string, error) {
	dir := filepath.Join(work, "packed-frontend")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	result := make(map[string]string)
	var buf bytes.Buffer
	writer, err := zlib.NewWriterLevel(&buf, zlib.BestCompression)
	if err != nil {
		return nil, err
	}
	write := func(name string, data []byte) error {
		buf.Reset()
		writer.Reset(&buf)
		if _, err := writer.Write(data); err != nil {
			return err
		}
		if err := writer.Close(); err != nil {
			return err
		}
		dest := filepath.Join(dir, name)
		result[filepath.Join(root, name)] = dest
		return os.WriteFile(dest, buf.Bytes(), 0644)
	}

	// Keep adjacent files together for locality and better compression.
	// A file larger than a block always has its own block.
	type location [3]int
	index := make(map[string]location)
	seen := make(map[[sha256.Size]byte]location)
	var chunk []byte
	block := 0
	flush := func() error {
		if err := write(strconv.Itoa(block), chunk); err != nil {
			return err
		}
		block++
		chunk = nil
		return nil
	}
	for _, key := range slices.Sorted(maps.Keys(files)) {
		name, err := filepath.Rel(root, key)
		if err != nil {
			return nil, err
		}
		name = filepath.ToSlash(name)
		data, err := os.ReadFile(files[key])
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		if loc, ok := seen[sum]; ok {
			index[name] = loc
			continue
		}
		if chunk != nil && len(chunk)+len(data) > 256<<10 {
			if err := flush(); err != nil {
				return nil, err
			}
		}
		loc := location{block, len(chunk), len(data)}
		index[name], seen[sum] = loc, loc
		if chunk == nil {
			chunk = data
		} else {
			chunk = append(chunk, data...)
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	data, err := json.Marshal(index)
	if err != nil {
		return nil, err
	}
	if err := write("index", data); err != nil {
		return nil, fmt.Errorf("write frontend index: %w", err)
	}
	return result, nil
}
