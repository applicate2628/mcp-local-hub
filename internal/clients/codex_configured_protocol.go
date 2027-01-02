package clients

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"hash"
	"path/filepath"

	"mcp-local-hub/internal/buildinfo"
	"mcp-local-hub/internal/process"
)

// This private native codec is driven serially by the existing strict stream
// owner. It owns no process, pipe, writer, lock or caller callback. Each chunk
// is copied only into the bounded partial frame; the caller's slice is never
// retained. Complete original stdout/stderr remain in StrictRunResult.
type codexConfiguredReadSequence struct {
	initialize, read []byte
	resultKeys       []string
	inputLimit       int
	started, ready   bool
	complete         bool
	pending          []byte
	response         []byte
	observed         hash.Hash
	observedBytes    int
}

var _ process.StrictRunInputSequence = (*codexConfiguredReadSequence)(nil)

func newCodexConfiguredReadSequence(root string) (*codexConfiguredReadSequence, error) {
	return newCodexAppServerReadSequence(root, codexNativeConfiguredRead)
}

func newCodexAppServerReadSequence(root string, kind codexNativeReadKind) (*codexConfiguredReadSequence, error) {
	if !filepath.IsAbs(root) {
		return nil, ErrProjectClientInvalid
	}
	var method string
	var params map[string]any
	var resultKeys []string
	switch kind {
	case codexNativeConfiguredRead:
		method = "config/read"
		params = map[string]any{"cwd": root, "includeLayers": true}
		resultKeys = []string{"config", "origins", "layers"}
	case codexNativeHooksList:
		method = "hooks/list"
		params = map[string]any{"cwds": []string{root}}
		resultKeys = []string{"data"}
	default:
		return nil, ErrProjectClientInvalid
	}
	version, _, _ := buildinfo.Get()
	frame := func(value any) ([]byte, error) {
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		return append(raw, '\n'), nil
	}
	initialize, err := frame(map[string]any{"id": 0, "method": "initialize", "params": map[string]any{
		"clientInfo": map[string]any{"name": "mcp_local_hub_config_reader", "title": "MCP Local Hub configuration reader", "version": version},
	}})
	if err != nil {
		return nil, err
	}
	initialized, err := frame(map[string]any{"method": "initialized", "params": map[string]any{}})
	if err != nil {
		return nil, err
	}
	read, err := frame(map[string]any{"id": 1, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	followup := append(initialized, read...)
	return &codexConfiguredReadSequence{initialize: initialize, read: followup, resultKeys: resultKeys, inputLimit: len(initialize) + len(followup), observed: sha256.New()}, nil
}

func (s *codexConfiguredReadSequence) Advance(ctx context.Context, chunk []byte, eof bool) ([]byte, bool, error) {
	if s == nil || ctx == nil || s.observed == nil {
		return nil, false, ErrProjectClientInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if !s.started {
		if len(chunk) != 0 || eof {
			return nil, false, errors.New("configured protocol initial state invalid")
		}
		s.started = true
		return bytes.Clone(s.initialize), false, nil
	}
	if s.complete {
		return nil, true, nil
	}
	if eof {
		return nil, false, errors.New("configured protocol ended before matching response")
	}
	if len(chunk) > codexProviderInventoryStdoutLimit-s.observedBytes {
		return nil, false, errors.New("configured protocol exceeds native output budget")
	}
	s.observedBytes += len(chunk)
	_, _ = s.observed.Write(chunk)
	s.pending = append(s.pending, chunk...)
	var next []byte
	for {
		newline := bytes.IndexByte(s.pending, '\n')
		if newline < 0 {
			return next, false, nil
		}
		line := s.pending[:newline]
		message, err := codexConfiguredObject(line)
		if err != nil {
			return nil, false, errors.New("configured protocol frame invalid")
		}
		if _, present := message["jsonrpc"]; present {
			return nil, false, errors.New("configured protocol envelope unsupported")
		}
		if method, notification := message["method"]; notification {
			_, hasID := message["id"]
			_, hasResult := message["result"]
			_, hasError := message["error"]
			if hasID || hasResult || hasError || !codexConfiguredNonemptyString(method) {
				return nil, false, errors.New("configured protocol notification invalid")
			}
		} else {
			_, hasError := message["error"]
			if hasError || !codexConfiguredKeys(message, "id", "result") {
				return nil, false, errors.New("configured protocol response unsuccessful")
			}
			result, err := codexConfiguredObject(message["result"])
			if err != nil {
				return nil, false, errors.New("configured protocol result invalid")
			}
			if !s.ready {
				if !bytes.Equal(message["id"], []byte("0")) {
					return nil, false, errors.New("configured initialize response ID mismatch")
				}
				s.ready = true
				next = bytes.Clone(s.read)
			} else {
				if len(next) != 0 || !bytes.Equal(message["id"], []byte("1")) || !codexConfiguredKeys(result, s.resultKeys...) {
					return nil, false, errors.New("configured read response ID or shape invalid")
				}
				s.response, s.complete = bytes.Clone(line), true
				s.pending = nil
				return nil, true, nil
			}
		}
		remaining := s.pending[newline+1:]
		copy(s.pending, remaining)
		s.pending = s.pending[:len(remaining)]
	}
}

func (s *codexConfiguredReadSequence) validateCapture(capture process.StrictRunCapture) error {
	if s == nil || !s.complete || len(s.response) == 0 || s.observedBytes > len(capture.Prefix) {
		return ErrCodexConfiguredNativeProofUnavailable
	}
	actual := sha256.Sum256(capture.Prefix[:s.observedBytes])
	if !bytes.Equal(s.observed.Sum(nil), actual[:]) {
		return ErrCodexConfiguredNativeProofUnavailable
	}
	return nil
}
