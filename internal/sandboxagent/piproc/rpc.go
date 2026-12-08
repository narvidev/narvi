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

// rpcClient is the minimal JSONL client this Step needs: commands
// correlated by id, every other record handed to onEvent. Records are
// split on LF only, as pi's protocol requires (a JSON string may hold
// U+2028); a trailing CR is dropped. The pi adapter grows it.
type rpcClient struct {
	w       io.Writer
	writeMu sync.Mutex

	mu      sync.Mutex
	nextID  uint64
	pending map[string]chan rpcResponse

	// done is closed when the read loop ends; readErr says why.
	done    chan struct{}
	readErr error

	onEvent func(json.RawMessage)
}

func newRPCClient(w io.Writer, onEvent func(json.RawMessage)) *rpcClient {
	return &rpcClient{w: w, pending: map[string]chan rpcResponse{}, done: make(chan struct{}), onEvent: onEvent}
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
	line, err := json.Marshal(record)
	if err != nil {
		return nil, fmt.Errorf("piproc: encode %s: %w", kind, err)
	}
	c.writeMu.Lock()
	_, err = c.w.Write(append(line, '\n'))
	c.writeMu.Unlock()
	if err != nil {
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
// its caller and each other record to onEvent. It returns nil at the
// stream's end; why it ended is kept for callers still waiting.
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
