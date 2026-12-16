package opencodelive

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxToolResponseBytes bounds the response body the tool hands back:
// the recorder's and the budget read's answers are a few hundred bytes.
const maxToolResponseBytes = 64 << 10

// requestTool is the one MCP tool a live review gets: it makes exactly
// two requests, the verdict post to the recorder (POST, verdictURL
// exactly) and the cost-budget read (GET, budgetURL with any query), and
// refuses anything else, so it is no way to reach any other address. The
// request is handed to the recorder's handler in this process: the tool
// opens no connection, so it needs no HTTP client.
type requestTool struct {
	verdictURL, budgetURL *url.URL
	recorder              http.Handler
}

// toolArgs is the tool's input (ToolInputSchema).
type toolArgs struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// server is the MCP server holding only the request tool.
func (rt *requestTool) server() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: MCPServerName, Version: "1"}, nil)
	s.AddTool(&mcp.Tool{Name: ToolName, Description: ToolDescription, InputSchema: json.RawMessage(ToolInputSchema)}, rt.call)
	return s
}

// handler serves the MCP server over streamable HTTP, stateless, each
// response a plain JSON body.
func (rt *requestTool) handler() http.Handler {
	s := rt.server()
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}

// allowed reports whether method and raw name one of the two requests the
// tool makes, and the URL to make it to.
func (rt *requestTool) allowed(method, raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return nil, false
	}
	switch method {
	case http.MethodPost:
		return u, u.String() == rt.verdictURL.String()
	case http.MethodGet:
		return u, u.Scheme == rt.budgetURL.Scheme && u.Host == rt.budgetURL.Host && u.Path == rt.budgetURL.Path && u.RawPath == ""
	default:
		return nil, false
	}
}

// call runs one tool call: the arguments read strictly, the request
// checked against the two the tool makes, then served by the recorder.
// A refusal is a tool error the reviewer reads; the recorder's answer,
// whatever its status, is the result.
func (rt *requestTool) call(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var args toolArgs
	dec := json.NewDecoder(bytes.NewReader(req.Params.Arguments))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return toolError("invalid arguments: " + err.Error()), nil
	}
	method := strings.ToUpper(args.Method)
	u, ok := rt.allowed(method, args.URL)
	if !ok {
		return toolError(fmt.Sprintf("refused: %s %s is not one of the two requests this tool makes (POST to the verdict URL, GET of the cost-budget URL)", args.Method, args.URL)), nil
	}
	header := http.Header{}
	for name, value := range args.Headers {
		header.Set(name, value)
	}
	httpReq := (&http.Request{
		Method:        method,
		URL:           u,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        header,
		Body:          io.NopCloser(strings.NewReader(args.Body)),
		ContentLength: int64(len(args.Body)),
		Host:          u.Host,
		RemoteAddr:    "127.0.0.1:0",
		RequestURI:    u.RequestURI(),
	}).WithContext(ctx)
	rec := &responseRecorder{header: http.Header{}}
	rt.recorder.ServeHTTP(rec, httpReq)
	status := rec.status
	if status == 0 {
		status = http.StatusOK
	}
	text := "HTTP " + strconv.Itoa(status) + " " + http.StatusText(status) + "\n\n" + rec.body.String()
	if rec.truncated {
		text += "\n[response body cut]"
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
}

func toolError(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// responseRecorder is the http.ResponseWriter a tool call's request is
// served into, its body bounded.
type responseRecorder struct {
	header    http.Header
	status    int
	body      bytes.Buffer
	truncated bool
}

func (r *responseRecorder) Header() http.Header { return r.header }

func (r *responseRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

func (r *responseRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	room := maxToolResponseBytes - r.body.Len()
	if len(p) > room {
		r.body.Write(p[:max(room, 0)])
		r.truncated = true
		return len(p), nil
	}
	return r.body.Write(p)
}
