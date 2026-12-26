// Package mcp exposes the gGo harness as a lightweight stdio MCP server
// (docs/roadmap.md Phase 4 / docs/harness-and-boundaries.md §4):
// ggo_project_map / ggo_endpoint_inspect / ggo_check_diff /
// ggo_run_behavior_test. All text outputs are truncated to MaxChars and
// shaped by deterministic input schemas. Stdlib JSON-RPC only — no SDK.
package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

// Options 配置 server 行为。
type Options struct {
	// Root 项目根（默认当前目录）。
	Root string
	// MaxChars 每个工具文本输出的上限（缺省 12000）。
	MaxChars int
	// TestTimeout go test 单次执行超时（缺省 120s）。
	TestTimeout int // seconds
}

func (o *Options) fill() {
	if o.Root == "" {
		o.Root = "."
	}
	if o.MaxChars <= 0 {
		o.MaxChars = 12000
	}
	if o.TestTimeout <= 0 {
		o.TestTimeout = 120
	}
}

// jsonrpc 2.0 信封。
type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolDef struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema any    `json:"inputSchema"`
}

// Server 是 stdio JSON-RPC 循环。
type Server struct {
	opts Options
	out  io.Writer
	mu   sync.Mutex
}

// NewServer 构造 server；root 必须存在（由调用方校验）。
func NewServer(opts Options, out io.Writer) *Server {
	opts.fill()
	return &Server{opts: opts, out: out}
}

const maxRequestLineBytes = 4 << 20 // 4 MiB

// readLine reads a single '\n'-terminated line up to limit bytes. If a line
// exceeds limit, the remainder is discarded up to '\n' (or EOF/error) and
// tooLong is reported true so Serve never buffers unbounded input.
func readLine(br *bufio.Reader, limit int) (line []byte, tooLong bool, err error) {
	for {
		frag, rerr := br.ReadSlice('\n')
		if !tooLong {
			if len(line)+len(frag) > limit {
				tooLong = true
				line = nil
			} else {
				line = append(line, frag...)
			}
		}
		if rerr == bufio.ErrBufferFull {
			continue
		}
		return line, tooLong, rerr
	}
}

// Serve 从 in 逐行读 JSON-RPC 请求直到 EOF；返回读循环错误（EOF 视为正常结束）。
func (s *Server) Serve(in io.Reader) error {
	br := bufio.NewReader(in)
	for {
		line, tooLong, err := readLine(br, maxRequestLineBytes)
		if err != nil && err != io.EOF {
			return err
		}
		if tooLong {
			if werr := s.write(response{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}}); werr != nil {
				return werr
			}
		} else if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			var req request
			if uerr := json.Unmarshal(trimmed, &req); uerr != nil {
				// 坏 JSON：回 parse error（id=null）后继续。
				if werr := s.write(response{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}}); werr != nil {
					return werr
				}
			} else if req.Method != "" {
				if resp := s.dispatch(req); resp != nil {
					if werr := s.write(*resp); werr != nil {
						return werr
					}
				}
			}
		}
		if err == io.EOF {
			return nil
		}
	}
}

// dispatch 返回要回写的响应；notification 返回 nil。
func (s *Server) dispatch(req request) *response {
	// notification（无 id）不回包。
	if len(req.ID) == 0 || string(req.ID) == "null" {
		return nil
	}
	switch req.Method {
	case "initialize":
		return s.ok(req.ID, map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "ggo-harness", "version": "0.1.0"},
		})
	case "ping":
		return s.ok(req.ID, map[string]any{})
	case "tools/list":
		return s.ok(req.ID, map[string]any{"tools": toolDefinitions()})
	case "tools/call":
		return s.callTool(req)
	default:
		return s.err(req.ID, &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)})
	}
}

func (s *Server) callTool(req request) *response {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return s.err(req.ID, &rpcError{Code: -32602, Message: "invalid params: " + err.Error()})
	}
	text, toolErr := s.runTool(params.Name, params.Arguments)
	if toolErr != nil {
		// 工具级错误按 MCP 惯例以 isError 结果返回（不是协议错误）。
		return s.ok(req.ID, map[string]any{
			"content": []map[string]any{{"type": "text", "text": toolErr.Error()}},
			"isError": true,
		})
	}
	return s.ok(req.ID, map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
	})
}

func (s *Server) ok(id json.RawMessage, result any) *response {
	return &response{JSONRPC: "2.0", ID: id, Result: result}
}

func (s *Server) err(id json.RawMessage, e *rpcError) *response {
	return &response{JSONRPC: "2.0", ID: id, Error: e}
}

func (s *Server) write(resp response) error {
	b, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err = fmt.Fprintf(s.out, "%s\n", b)
	return err
}
