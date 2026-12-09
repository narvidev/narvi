package piproc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
)

// maxRecordBytes bounds one RPC record pi writes. Events carry tool output
// and message text; this is a generous ceiling, not a tuned value.
const maxRecordBytes = 64 << 20

// ErrRPCClosed means pi's stdout ended: the process exited or closed it.
var ErrRPCClosed = errors.New("piproc: pi's RPC stream ended")

// RPCError is a command pi answered with success false.
type RPCError struct {
	// Command is the command's type.
	Command string
	// Message is pi's error text.
	Message string
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("piproc: pi refused %s: %s", e.Command, e.Message)
}

// rpcResponse is pi's answer to one command.
type rpcResponse struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Error   string          `json:"error"`
	Data    json.RawMessage `json:"data"`
}

// The dialog methods of pi's extension UI subprotocol: each blocks the
// extension that asked until an extension_ui_response answers it, and
// only a timeout or an abort signal resolves it otherwise
// (docs/rpc-extension-ui.md in pi's package). Every other method (notify,
// setStatus, setWidget, setTitle, set_editor_text) is fire and forget.
var dialogMethods = map[string]bool{"select": true, "confirm": true, "input": true, "editor": true}

// DialogHandler is offered every dialog request pi writes; it returns true
// when it answers the request itself (with Process.AnswerDialog), false to
// have it answered cancelled at once. It runs on the reading goroutine
// and must not block.
type DialogHandler func(id, method string, raw json.RawMessage) bool

// rpcClient is the JSONL client: commands correlated by id, every other
// record handed to onEvent. Records are split on LF only, as pi's
// protocol requires (a JSON string may hold U+2028); a trailing CR is
// dropped. Extension UI requests are handled on the reading goroutine
// before onEvent sees them: a status is recorded by key, and a dialog no
// handler claims is answered cancelled at once, since an unanswered
// dialog blocks pi forever (Step 210 decision 16).
type rpcClient struct {
	w       io.Writer
	writeMu sync.Mutex

	mu      sync.Mutex
	nextID  uint64
	pending map[string]chan rpcResponse

	// done is closed when the read loop ends; readErr says why.
	done    chan struct{}
	readErr error

	onEvent  func(json.RawMessage)
	onDialog DialogHandler

	// statuses are the extension statuses pi reported, by key; dropped
	// counts lines that are not a JSON record; cancelled counts dialogs
	// answered cancelled. Guarded by mu.
	statuses  map[string]string
	dropped   int
	cancelled int
}

func newRPCClient(w io.Writer, onEvent func(json.RawMessage), onDialog DialogHandler) *rpcClient {
	return &rpcClient{
		w: w, pending: map[string]chan rpcResponse{}, done: make(chan struct{}),
		onEvent: onEvent, onDialog: onDialog, statuses: map[string]string{},
	}
}

// write sends one record.
func (c *rpcClient) write(record any) error {
	line, err := json.Marshal(record)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.w.Write(append(line, '\n'))
	return err
}

// answerDialog answers dialog id with fields (value, confirmed or
// cancelled).
func (c *rpcClient) answerDialog(id string, fields map[string]any) error {
	record := map[string]any{"type": "extension_ui_response", "id": id}
	for k, v := range fields {
		if k != "type" && k != "id" {
			record[k] = v
		}
	}
	return c.write(record)
}

// status is the extension status pi last reported under key.
func (c *rpcClient) status(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.statuses[key]
	return v, ok
}

// counts returns the lines dropped and the dialogs cancelled so far.
func (c *rpcClient) counts() (dropped, cancelled int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dropped, c.cancelled
}

// handleUIRequest records a status and answers a dialog no handler
// claims; it returns nothing, since the record goes on to onEvent either
// way.
func (c *rpcClient) handleUIRequest(line []byte) {
	var req struct {
		ID         string  `json:"id"`
		Method     string  `json:"method"`
		StatusKey  string  `json:"statusKey"`
		StatusText *string `json:"statusText"`
	}
	if json.Unmarshal(line, &req) != nil {
		return
	}
	switch {
	case req.Method == "setStatus" && req.StatusKey != "":
		c.mu.Lock()
		if req.StatusText == nil {
			delete(c.statuses, req.StatusKey)
		} else {
			c.statuses[req.StatusKey] = *req.StatusText
		}
		c.mu.Unlock()
	case dialogMethods[req.Method] && req.ID != "":
		if c.onDialog != nil && c.onDialog(req.ID, req.Method, append(json.RawMessage(nil), line...)) {
			return
		}
		if c.answerDialog(req.ID, map[string]any{"cancelled": true}) == nil {
			c.mu.Lock()
			c.cancelled++
			c.mu.Unlock()
		}
	}
}

// call sends cmd, which must hold a "type", with a fresh id, and waits for
// pi's answer, ctx's end or the stream's end. A success false answer is an
// *RPCError.
func (c *rpcClient) call(ctx context.Context, cmd map[string]any) (json.RawMessage, error) {
	kind, _ := cmd["type"].(string)
	c.mu.Lock()
	c.nextID++
	id := "narvi-" + strconv.FormatUint(c.nextID, 10)
	ch := make(chan rpcResponse, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	record := make(map[string]any, len(cmd)+1)
	for k, v := range cmd {
		record[k] = v
	}
	record["id"] = id
	if err := c.write(record); err != nil {
		return nil, fmt.Errorf("piproc: send %s: %w", kind, err)
	}

	select {
	case resp := <-ch:
		if !resp.Success {
			return nil, &RPCError{Command: kind, Message: resp.Error}
		}
		return resp.Data, nil
	case <-c.done:
		return nil, fmt.Errorf("piproc: %s: %w", kind, c.closedErr())
	case <-ctx.Done():
		return nil, fmt.Errorf("piproc: %s: no answer: %w", kind, ctx.Err())
	}
}

// readLoop reads pi's stdout until it ends, delivering each response to
// its caller and each other record to onEvent, an extension UI request
// once handled. A line that is not a JSON record is dropped and counted:
// the commands pi runs share its user and can write into its stdout, so
// no record is trusted for more than its shape. It returns nil at the
// stream's end, a record over maxRecordBytes included; why it ended is
// kept for callers still waiting, and the adapter treats a stream that
// ended while pi is alive as fatal.
func (c *rpcClient) readLoop(r io.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxRecordBytes)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var head struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if json.Unmarshal(line, &head) != nil {
			c.mu.Lock()
			c.dropped++
			c.mu.Unlock()
			continue
		}
		if head.Type == "response" && head.ID != "" {
			c.mu.Lock()
			ch, ok := c.pending[head.ID]
			c.mu.Unlock()
			if ok {
				var resp rpcResponse
				if err := json.Unmarshal(line, &resp); err == nil {
					// Never blocks the loop: a second answer to one id
					// is dropped.
					select {
					case ch <- resp:
					default:
					}
				}
				continue
			}
		}
		if head.Type == "extension_ui_request" {
			c.handleUIRequest(line)
		}
		if c.onEvent != nil {
			c.onEvent(json.RawMessage(append([]byte(nil), line...)))
		}
	}
	c.mu.Lock()
	c.readErr = sc.Err()
	c.mu.Unlock()
	close(c.done)
	return nil
}

func (c *rpcClient) closedErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.readErr != nil {
		return fmt.Errorf("%w: %w", ErrRPCClosed, c.readErr)
	}
	return ErrRPCClosed
}
