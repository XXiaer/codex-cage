package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"

	"github.com/klauspost/compress/zstd"
)

// A docker save archive can contain a second server from an older image
// build. Inspect each layer, including lower layers hidden by later writes.
// The manifest may come after the blobs, which also include non-layer JSON.
func imageRuntimes(r io.Reader) ([][]byte, error) {
	image, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	defer image.Close()
	tr := tar.NewReader(image)
	var manifest []struct{ Layers []string }
	var hashes [][]byte
	layers := make(map[string]error)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		name := path.Clean(h.Name)
		if name == "manifest.json" {
			if manifest != nil || h.Size > 8<<20 {
				return nil, errors.New("invalid Docker image manifest")
			}
			data, err := io.ReadAll(tr)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(data, &manifest); err != nil {
				return nil, err
			}
			continue
		}
		if _, seen := layers[name]; seen {
			return nil, fmt.Errorf("duplicate image blob: %q", name)
		}
		found, err := layerRuntimes(tr)
		hashes = append(hashes, found...)
		layers[name] = err
	}
	if _, err := io.Copy(io.Discard, image); err != nil {
		return nil, err
	}
	if len(manifest) == 0 {
		return nil, errors.New("missing Docker image manifest")
	}
	for _, m := range manifest {
		if len(m.Layers) == 0 {
			return nil, errors.New("missing image layers")
		}
		for _, layer := range m.Layers {
			err, ok := layers[path.Clean(layer)]
			if !ok {
				return nil, fmt.Errorf("missing image layer: %q", layer)
			}
			if err != nil {
				return nil, fmt.Errorf("read image layer %q: %w", layer, err)
			}
		}
	}
	return hashes, nil
}

func layerRuntimes(blob io.Reader) ([][]byte, error) {
	buf := bufio.NewReader(blob)
	magic, err := buf.Peek(4)
	if err != nil {
		return nil, io.ErrUnexpectedEOF
	}
	var r io.Reader = buf
	switch {
	case string(magic[:2]) == "\x1f\x8b":
		gz, err := gzip.NewReader(buf)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		r = gz
	case string(magic) == "\x28\xb5\x2f\xfd":
		z, err := zstd.NewReader(buf, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, err
		}
		defer z.Close()
		r = z
	}
	var hashes [][]byte
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			_, err = io.Copy(io.Discard, r)
			return hashes, err
		}
		if err != nil {
			return hashes, err
		}
		switch path.Clean("/" + h.Name) {
		case "/usr/local/lib/cage-runtime", "/usr/local/lib/container-runtime":
			if h.Typeflag != tar.TypeReg {
				return hashes, errors.New("expected a regular runtime executable")
			}
			sum := sha256.New()
			if _, err := io.Copy(sum, tr); err != nil {
				return hashes, err
			}
			hashes = append(hashes, sum.Sum(nil))
		}
	}
}
