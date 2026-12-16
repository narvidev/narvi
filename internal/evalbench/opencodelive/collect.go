package opencodelive

import (
	"strings"
	"sync"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/evalbench"
)

// collector is a case's event sink. It charges every step_finish of the
// turn and of its sub-tasks to the run's meter, keeps the case's own
// priced spend for the cost-budget read, and collects each sub-task's
// final output as a review pass. The runtime calls it from its event
// goroutine while the recorder reads the spend, hence the mutex.
type collector struct {
	meter evalbench.StepMeter

	mu       sync.Mutex
	steps    int
	spentUSD float64
	// subTasks are the turn's sub-tasks in the order they started.
	subTasks []*subTask
	bySubID  map[string]*subTask
	// results are the main lane's tool results, by call id: a task call's
	// result is what its sub-agent handed back to the reviewer.
	results map[string]string
	ended   *sandboxws.ExecutionComplete
}

type subTask struct {
	id, name, parentCallID string
	// texts are the sub-task's text parts, in order, each its newest
	// frame (a part's frames are cumulative).
	texts   []string
	textIdx map[string]int
}

func newCollector(meter evalbench.StepMeter) *collector {
	return &collector{meter: meter, bySubID: map[string]*subTask{}, results: map[string]string{}}
}

// sink is the ports.EventSink the case's turn streams to.
func (c *collector) sink(event ports.AgentEvent) {
	switch e := event.Payload.(type) {
	case sandboxws.StepFinish:
		c.chargeStep(e)
	case *sandboxws.StepFinish:
		c.chargeStep(*e)
	case sandboxws.SubTaskStart:
		c.startSubTask(e)
	case *sandboxws.SubTaskStart:
		c.startSubTask(*e)
	case sandboxws.Token:
		c.token(e)
	case *sandboxws.Token:
		c.token(*e)
	case sandboxws.ToolResult:
		c.toolResult(e)
	case *sandboxws.ToolResult:
		c.toolResult(*e)
	case sandboxws.ExecutionComplete:
		c.end(e)
	case *sandboxws.ExecutionComplete:
		c.end(*e)
	}
}

// chargeStep charges one step to the run's meter, outside the lock: a
// charge that stops the run cancels the case, and nothing here waits on
// that.
func (c *collector) chargeStep(e sandboxws.StepFinish) {
	usd := (*float64)(e.Cost.Usd)
	c.mu.Lock()
	c.steps++
	if usd != nil && *usd > 0 {
		c.spentUSD += *usd
	}
	c.mu.Unlock()
	c.meter.Charge(e.Cost.Tokens.Input, e.Cost.Tokens.Output, usd)
}

func (c *collector) startSubTask(e sandboxws.SubTaskStart) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.bySubID[e.SubTaskId]; ok {
		return
	}
	name := e.Label
	if e.SubAgentType != nil && *e.SubAgentType != "" {
		name = *e.SubAgentType
	}
	st := &subTask{id: e.SubTaskId, name: name, textIdx: map[string]int{}}
	if e.ParentCallId != nil {
		st.parentCallID = *e.ParentCallId
	}
	c.subTasks = append(c.subTasks, st)
	c.bySubID[e.SubTaskId] = st
}

func (c *collector) token(e sandboxws.Token) {
	if e.SubTaskId == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.bySubID[*e.SubTaskId]
	if !ok {
		return
	}
	if i, seen := st.textIdx[e.MessageId]; seen {
		st.texts[i] = e.Text
		return
	}
	st.textIdx[e.MessageId] = len(st.texts)
	st.texts = append(st.texts, e.Text)
}

func (c *collector) toolResult(e sandboxws.ToolResult) {
	if e.SubTaskId != nil {
		return
	}
	out, ok := e.Output["output"].(string)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.results[e.CallId] = out
}

func (c *collector) end(e sandboxws.ExecutionComplete) {
	if e.SubTaskId != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended == nil {
		c.ended = &e
	}
}

// spent is the case's priced spend so far, for the cost-budget read.
func (c *collector) spent() (float64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.spentUSD, true
}

// started reports whether a model step happened.
func (c *collector) started() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.steps > 0
}

// passes are the review passes, one per sub-task in the order they
// started: named by the sub-agent the reviewer spawned, its output what
// that sub-agent handed back to the reviewer (the task call's result),
// else, when no result arrived (a cancelled turn), the sub-task's own
// text.
func (c *collector) passes() []evalbench.PassOutput {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]evalbench.PassOutput, 0, len(c.subTasks))
	for _, st := range c.subTasks {
		output, ok := c.results[st.parentCallID]
		if !ok || st.parentCallID == "" {
			output = strings.Join(st.texts, "\n")
		}
		out = append(out, evalbench.PassOutput{Name: st.name, Output: output})
	}
	return out
}
