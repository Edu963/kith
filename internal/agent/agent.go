// Package agent runs one task: gather room context, call the model, run
// tools (with approval for writes), stream the answer into the thread and
// record usage, memory and audit events.
package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/Edu963/kith/internal/approval"
	"github.com/Edu963/kith/internal/budget"
	"github.com/Edu963/kith/internal/checklist"
	"github.com/Edu963/kith/internal/commands"
	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/llm"
	"github.com/Edu963/kith/internal/matrix"
	"github.com/Edu963/kith/internal/memory"
	"github.com/Edu963/kith/internal/observability"
	"github.com/Edu963/kith/internal/pii"
	"github.com/Edu963/kith/internal/policy"
	"github.com/Edu963/kith/internal/prompt"
	"github.com/Edu963/kith/internal/store"
	"github.com/Edu963/kith/internal/tools"
)

// ToolProvider lists and runs MCP tools.
type ToolProvider interface {
	ForRoom(allow []string) []tools.Tool
	Call(ctx context.Context, t tools.Tool, input json.RawMessage) (tools.Result, error)
}

// Trigger kinds.
const (
	TriggerMention  = "mention"
	TriggerDM       = "dm"
	TriggerAmbient  = "ambient"
	TriggerSchedule = "schedule"
)

// Task is one request to the agent.
type Task struct {
	RoomID        id.RoomID
	ThreadRoot    id.EventID // thread to answer in
	ReplyTo       id.EventID // the triggering event (excluded from history)
	Requester     id.UserID
	RequesterName string
	Text          string
	Trigger       string
}

// Deps are the runner's collaborators. Optional ones may be nil.
type Deps struct {
	Cfg     *config.Config
	Chat    matrix.Chat
	LLM     llm.Client
	Store   store.Store
	Pricer  *llm.Pricer
	Metrics *observability.Metrics
	Log     *slog.Logger
	// OperatorInstructions is the content of agent.system_prompt_file.
	OperatorInstructions string
	// Memory updates room memory after successful tasks (optional).
	Memory *memory.Updater
	// Tools provides MCP tools (optional).
	Tools ToolProvider
	// Approvals asks the room to approve write tools. Without it, write
	// tools are refused (fail closed).
	Approvals *approval.Registry
	// Budget enforces spend caps (optional).
	Budget *budget.Guard
	// PII redacts text sent to the model (optional; nil = no filter).
	PII pii.Filter
}

// Runner executes tasks with bounded concurrency.
type Runner struct {
	d   Deps
	sem chan struct{}
}

// New creates a Runner.
func New(d Deps) *Runner {
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	if d.Metrics == nil {
		d.Metrics = observability.NewMetrics()
	}
	if d.Pricer == nil {
		d.Pricer = llm.PricerFor(d.Cfg)
	}
	return &Runner{d: d, sem: make(chan struct{}, d.Cfg.Agent.MaxConcurrentTasks)}
}

// Outcome summarises a finished task.
type Outcome struct {
	TaskID  string
	Reply   id.EventID
	Text    string
	Usage   llm.Usage
	Cost    int64
	Turns   int
	Outcome string // ok, error, refused, budget
}

// taskState is per-task mutable state shared by the loop and tool handlers.
type taskState struct {
	task    Task
	taskID  string
	roomCfg store.RoomConfig
	tools   map[string]tools.Tool // by model name
	tracker *checklist.Tracker
	// restore maps model-space text (possibly PII-redacted) back to real text.
	restore func(string) string
	pii     *pii.Session
	// checklist is whether update_checklist was offered to the model.
	checklist bool
}

func newTaskID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "t_" + hex.EncodeToString(b)
}

// Run executes a task synchronously.
func (r *Runner) Run(ctx context.Context, t Task) Outcome {
	select {
	case r.sem <- struct{}{}:
	case <-ctx.Done():
		return Outcome{Outcome: "error"}
	}
	defer func() { <-r.sem }()
	r.d.Metrics.ActiveTasks.Inc()
	defer r.d.Metrics.ActiveTasks.Dec()

	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, r.d.Cfg.Agent.TaskTimeout)
	defer cancel()
	out := r.run(ctx, t)
	r.d.Metrics.TasksTotal.WithLabelValues(t.Trigger, out.Outcome).Inc()
	r.d.Metrics.TaskDuration.Observe(time.Since(start).Seconds())
	r.d.Log.Info("task finished", "task_id", out.TaskID, "room_id", t.RoomID, "trigger", t.Trigger,
		"outcome", out.Outcome, "turns", out.Turns, "tokens", out.Usage.Total(), "cost_microusd", out.Cost,
		"duration", time.Since(start).Round(time.Millisecond).String())
	return out
}

func (r *Runner) run(ctx context.Context, t Task) Outcome {
	out := Outcome{TaskID: newTaskID(), Outcome: "ok"}
	log := r.d.Log.With("task_id", out.TaskID, "room_id", t.RoomID)
	cfg := r.d.Cfg

	roomCfg, err := r.d.Store.GetRoomConfig(ctx, string(t.RoomID))
	if err != nil {
		// Fail closed: a zero config would drop the room's own budget caps and
		// approval level back to the global defaults.
		log.Error("load room config failed; refusing task", "err", err)
		out.Outcome = "error"
		out.Text = roomConfigUnavailableMsg
		evt, sendErr := r.d.Chat.Send(ctx, t.RoomID, matrix.Outgoing{Markdown: out.Text, Notice: true, ThreadRoot: t.ThreadRoot, ReplyTo: t.ReplyTo})
		if sendErr != nil {
			log.Warn("send room config failure notice", "err", sendErr)
		}
		out.Reply = evt
		return out
	}
	model := policy.Model(cfg, roomCfg)

	if msg, refused := r.checkBudget(ctx, t, roomCfg, out.TaskID); refused {
		out.Outcome = "budget"
		out.Text = msg
		evt, err := r.d.Chat.Send(ctx, t.RoomID, matrix.Outgoing{Markdown: msg, Notice: true, ThreadRoot: t.ThreadRoot, ReplyTo: t.ReplyTo})
		if err != nil {
			log.Warn("send budget refusal", "err", err)
		}
		out.Reply = evt
		return out
	}

	r.d.Chat.SetTyping(ctx, t.RoomID, true)
	typing := true
	stopTyping := func() {
		if typing {
			typing = false
			r.d.Chat.SetTyping(context.WithoutCancel(ctx), t.RoomID, false)
		}
	}
	defer stopTyping()

	in := r.gather(ctx, t, roomCfg)
	var roomTools []tools.Tool
	if r.d.Tools != nil {
		roomTools = r.d.Tools.ForRoom(roomCfg.AllowedTools)
	}
	in.HasTools = len(roomTools) > 0
	offerChecklist := cfg.OfferChecklist(in.HasTools)
	in.NoChecklist = !offerChecklist
	built := prompt.Build(in)
	log.Debug("prompt built", "history_included", built.Included, "history_dropped", built.Dropped)

	session := pii.NewSession(r.d.PII)
	userText, err := session.Redact(ctx, built.User)
	if err != nil {
		return r.failPII(ctx, t, &out, err)
	}
	messages := []llm.Message{llm.UserText(userText)}
	reply := newReplyStreamer(ctx, r.d.Chat, t.RoomID, t.ThreadRoot, t.ReplyTo, cfg.Agent.StreamEditInterval, log)
	st := &taskState{
		task: t, taskID: out.TaskID, roomCfg: roomCfg, tools: map[string]tools.Tool{},
		tracker: checklist.New(r.d.Chat, t.RoomID, t.ThreadRoot, log),
		pii:     session,
		// Not cancelled with the task: the final reply is restored after a
		// timeout too (Restore bounds sidecar calls itself).
		restore: func(s string) string { return session.Restore(context.WithoutCancel(ctx), s) },
	}
	reply.transform = st.restore
	var llmTools []llm.Tool
	if offerChecklist {
		llmTools = append(llmTools, checklistToolDef())
	}
	st.checklist = offerChecklist
	for _, rt := range roomTools {
		st.tools[rt.ModelName] = rt
		llmTools = append(llmTools, llm.Tool{Name: rt.ModelName, Description: describeTool(rt), InputSchema: rt.InputSchema})
	}

	var final string
	for turn := 0; turn < cfg.Agent.MaxTurns; turn++ {
		if turn > 0 {
			if msg, refused := r.checkBudget(ctx, t, roomCfg, out.TaskID); refused {
				out.Outcome = "budget"
				final = msg
				break
			}
		}
		out.Turns++
		reply.newTurn()
		resp, err := r.d.LLM.Stream(ctx, llm.Request{
			Model: model, System: built.System, Messages: messages, Tools: llmTools,
			MaxTokens: cfg.LLM().MaxTokens, Effort: cfg.LLM().Effort, Fallback: true, Purpose: purposeFor(t.Trigger),
		}, reply.onText)
		if err != nil {
			r.d.Metrics.ModelCalls.WithLabelValues(model, "error").Inc()
			log.Warn("model call failed", "err", err)
			out.Outcome = "error"
			final = "⚠️ Sorry — " + llm.UserFacingError(err)
			break
		}
		r.record(ctx, t, out.TaskID, resp, purposeFor(t.Trigger), &out)
		messages = append(messages, resp.AssistantMessage())

		if resp.StopReason == llm.StopRefusal {
			out.Outcome = "refused"
			final = "I can't help with that request."
			break
		}
		uses := resp.ToolUses()
		if resp.StopReason != llm.StopToolUse || len(uses) == 0 {
			final = st.restore(resp.Text())
			if resp.StopReason == llm.StopMaxTokens {
				final += "\n\n_(answer cut off: reached the output limit)_"
			}
			break
		}
		var results []llm.Block
		var piiErr error
		for _, u := range uses {
			res := r.execTool(ctx, st, u)
			if res.Result, piiErr = st.pii.Redact(ctx, res.Result); piiErr != nil {
				break
			}
			results = append(results, res)
		}
		if piiErr != nil {
			r.d.Metrics.PIIFilterErrors.Inc()
			log.Error("privacy filter failed on tool output; stopping task", "err", piiErr)
			out.Outcome = "pii_error"
			final = piiUnavailableMsg
			break
		}
		messages = append(messages, llm.Message{Role: "user", Blocks: results})
		if turn == cfg.Agent.MaxTurns-1 {
			out.Outcome = "error"
			final = "I stopped after the maximum number of steps without finishing. Try narrowing the request."
		}
	}
	if st.tracker.Active() {
		header := "Done"
		if out.Outcome != "ok" {
			header = "Stopped"
		}
		st.tracker.Finish(out.Outcome == "ok", header)
		st.tracker.Flush(context.WithoutCancel(ctx))
	}
	if strings.TrimSpace(final) == "" {
		final = "_(no answer)_"
	}
	out.Text = final
	out.Reply = reply.finish(context.WithoutCancel(ctx), final)
	stopTyping() // the answer is out; don't show "typing" during the memory update
	r.auditTask(ctx, t, model, &out)
	if out.Outcome == "ok" && cfg.Agent.MemoryUpdateEnabled && r.d.Memory != nil {
		if r.d.Budget == nil || r.d.Budget.Check(ctx, string(t.RoomID), roomCfg) == nil {
			r.updateMemory(ctx, t, in, &out)
		}
	}
	return out
}

const roomConfigUnavailableMsg = "⚠️ Sorry, I couldn't load this room's settings, so I'm not running the request. Please try again later."

const piiUnavailableMsg = "⚠️ The privacy filter is unavailable, so nothing more was sent to the model. Please try again later."

// failPII ends a task before any model call because redaction failed.
func (r *Runner) failPII(ctx context.Context, t Task, out *Outcome, err error) Outcome {
	r.d.Metrics.PIIFilterErrors.Inc()
	r.d.Log.Error("privacy filter failed; not calling the model", "task_id", out.TaskID, "room_id", t.RoomID, "err", err)
	r.audit(ctx, store.AuditEvent{RoomID: string(t.RoomID), Actor: string(t.Requester), Action: "pii.unavailable", Target: out.TaskID})
	out.Outcome = "pii_error"
	out.Text = piiUnavailableMsg
	evt, sendErr := r.d.Chat.Send(ctx, t.RoomID, matrix.Outgoing{Markdown: piiUnavailableMsg, Notice: true, ThreadRoot: t.ThreadRoot, ReplyTo: t.ReplyTo})
	if sendErr != nil {
		r.d.Log.Warn("send pii failure notice", "err", sendErr)
	}
	out.Reply = evt
	return *out
}

// checkBudget returns a refusal message when a cap is reached. Errors
// reading usage fail closed.
func (r *Runner) checkBudget(ctx context.Context, t Task, rc store.RoomConfig, taskID string) (string, bool) {
	if r.d.Budget == nil {
		return "", false
	}
	err := r.d.Budget.Check(ctx, string(t.RoomID), rc)
	if err == nil {
		return "", false
	}
	var ex *budget.ExceededError
	if !errors.As(err, &ex) {
		r.d.Log.Error("budget check failed; refusing task", "room_id", t.RoomID, "err", err)
		return "⚠️ Sorry, I couldn't check this room's budget, so I'm not running the request. Please try again later.", true
	}
	r.d.Metrics.BudgetRefusals.WithLabelValues(ex.Scope).Inc()
	r.audit(ctx, store.AuditEvent{RoomID: string(t.RoomID), Actor: string(t.Requester), Action: "budget.refused", Target: taskID,
		Details: map[string]any{"scope": ex.Scope, "used_microusd": ex.Used.CostMicros, "used_tokens": ex.Used.Tokens, "trigger": t.Trigger}})
	return ex.Message(time.Now(), r.d.Cfg.Matrix.CommandPrefix), true
}

// updateMemory runs the post-task memory update and accounts for its cost.
func (r *Runner) updateMemory(ctx context.Context, t Task, in prompt.Input, out *Outcome) {
	res, err := r.d.Memory.Update(ctx, memory.Exchange{
		RoomID: string(t.RoomID), Requester: string(t.Requester), Request: t.Text, Answer: out.Text, Thread: in.Thread,
	})
	var tokens, cost int64
	if res.Response != nil {
		cost = r.record(ctx, t, out.TaskID, res.Response, store.PurposeMemory, out)
		tokens = res.Response.Usage.Total()
	}
	if err != nil {
		r.d.Log.Warn("memory update failed", "task_id", out.TaskID, "room_id", t.RoomID, "err", err)
		return
	}
	if res.Added+res.Removed > 0 || res.SummaryUpdated {
		r.audit(ctx, store.AuditEvent{RoomID: string(t.RoomID), Actor: memory.Author, Action: "memory.update", Target: out.TaskID,
			Details: map[string]any{"added": res.Added, "removed": res.Removed, "summary_updated": res.SummaryUpdated},
			Tokens:  tokens, CostMicros: cost})
	}
}

// auditTask records the finished task. Message bodies are included only
// with audit.log_content.
func (r *Runner) auditTask(ctx context.Context, t Task, model string, out *Outcome) {
	details := map[string]any{"trigger": t.Trigger, "outcome": out.Outcome, "turns": out.Turns, "model": model, "event_id": string(t.ReplyTo)}
	if r.d.Cfg.Audit.LogContent {
		details["request"] = t.Text
		details["answer"] = out.Text
	}
	r.audit(ctx, store.AuditEvent{RoomID: string(t.RoomID), Actor: string(t.Requester), Action: "task." + t.Trigger,
		Target: out.TaskID, Details: details, Tokens: out.Usage.Total(), CostMicros: out.Cost})
}

func (r *Runner) audit(ctx context.Context, ev store.AuditEvent) {
	if err := r.d.Store.AppendAudit(context.WithoutCancel(ctx), ev); err != nil {
		r.d.Log.Error("audit append failed", "action", ev.Action, "err", err)
	}
}

// execTool runs one tool call and returns its tool_result block.
func (r *Runner) execTool(ctx context.Context, st *taskState, u llm.Block) llm.Block {
	switch u.ToolName {
	case ChecklistTool:
		if !st.checklist {
			return toolError(u, "update_checklist is not available here; just answer.")
		}
		return r.runChecklistTool(ctx, st, u)
	}
	if t, ok := st.tools[u.ToolName]; ok {
		return r.runMCPTool(ctx, st, t, u)
	}
	return toolError(u, fmt.Sprintf("unknown tool %q", u.ToolName))
}

// RecordUsage stores usage for a model call made outside a task (e.g. the
// ambient gate) and returns its cost in micro-USD.
func (r *Runner) RecordUsage(ctx context.Context, room id.RoomID, taskID string, resp *llm.Response, purpose string) int64 {
	return r.record(ctx, Task{RoomID: room}, taskID, resp, purpose, nil)
}

// purposeFor maps a trigger to the usage purpose of its model calls.
func purposeFor(trigger string) string {
	switch trigger {
	case TriggerAmbient:
		return store.PurposeAmbient
	case TriggerSchedule:
		return store.PurposeSchedule
	default:
		return store.PurposeTask
	}
}

// record stores usage for one model call.
func (r *Runner) record(ctx context.Context, t Task, taskID string, resp *llm.Response, purpose string, out *Outcome) int64 {
	cost := r.d.Pricer.CostMicros(resp.Model, resp.Usage)
	if out != nil {
		out.Usage.Add(resp.Usage)
		out.Cost += cost
	}
	r.d.Metrics.ModelCalls.WithLabelValues(resp.Model, "ok").Inc()
	r.d.Metrics.ModelTokens.WithLabelValues(resp.Model, "input").Add(float64(resp.Usage.InputTokens))
	r.d.Metrics.ModelTokens.WithLabelValues(resp.Model, "output").Add(float64(resp.Usage.OutputTokens))
	r.d.Metrics.ModelTokens.WithLabelValues(resp.Model, "cache_read").Add(float64(resp.Usage.CacheReadTokens))
	r.d.Metrics.ModelTokens.WithLabelValues(resp.Model, "cache_write").Add(float64(resp.Usage.CacheWriteTokens))
	r.d.Metrics.ModelCostMicros.WithLabelValues(resp.Model).Add(float64(cost))
	err := r.d.Store.RecordUsage(context.WithoutCancel(ctx), store.UsageRecord{
		RoomID: string(t.RoomID), TaskID: taskID, Model: resp.Model, Purpose: purpose,
		InputTokens: resp.Usage.InputTokens, OutputTokens: resp.Usage.OutputTokens,
		CacheRead: resp.Usage.CacheReadTokens, CacheWrite: resp.Usage.CacheWriteTokens, CostMicros: cost,
	})
	if err != nil {
		r.d.Log.Error("record usage", "err", err)
	}
	return cost
}

// poweredBy is how the system prompt names the model behind the bot.
func poweredBy(cfg *config.Config, model string) string {
	if cfg.Provider == config.ProviderOpenAI {
		return "`" + model + "`, a model your organisation hosts itself"
	}
	return "Claude"
}

// gather collects memory and history for the prompt.
func (r *Runner) gather(ctx context.Context, t Task, roomCfg store.RoomConfig) prompt.Input {
	cfg := r.d.Cfg
	in := prompt.Input{
		BotName: cfg.Agent.Name, BotUserID: string(r.d.Chat.BotUserID()), RoomID: string(t.RoomID),
		Trigger: t.Trigger, Requester: string(t.Requester), RequesterName: t.RequesterName,
		Request: t.Text, Now: time.Now(),
		HistoryBudget: cfg.Agent.HistoryTokenBudget, MemoryBudget: cfg.Agent.MemoryTokenBudget,
		OperatorInstructions: r.d.OperatorInstructions, RoomInstructions: roomCfg.SystemAddendum,
		PoweredBy: poweredBy(cfg, policy.Model(cfg, roomCfg)),
	}
	if items, err := r.d.Store.ListMemory(ctx, string(t.RoomID)); err == nil {
		in.Memory = items
	} else {
		r.d.Log.Warn("load room memory failed; answering without it", "room_id", t.RoomID, "err", err)
	}
	if links, err := r.d.Store.ListLinks(ctx, string(t.RoomID)); err == nil {
		for _, l := range links {
			items, err := r.d.Store.ListMemory(ctx, l.ToRoom)
			if err != nil {
				r.d.Log.Warn("load linked room memory failed", "room_id", t.RoomID, "linked_room", l.ToRoom, "err", err)
				continue
			}
			if len(items) > 0 {
				in.Linked = append(in.Linked, prompt.LinkedMemory{RoomID: l.ToRoom, Items: items})
			}
		}
	} else {
		r.d.Log.Warn("load room links failed; answering without linked memory", "room_id", t.RoomID, "err", err)
	}
	limit := cfg.Agent.HistoryMaxMessages
	isCmd := func(e matrix.HistoryEntry) bool { return commands.IsCommand(cfg.Matrix.CommandPrefix, e.Body) }
	inThread := map[id.EventID]bool{}
	if t.ThreadRoot != "" && t.ThreadRoot != t.ReplyTo {
		for _, e := range r.d.Chat.ThreadHistory(ctx, t.RoomID, t.ThreadRoot, limit) {
			inThread[e.EventID] = true
			if e.EventID != t.ReplyTo && !isCmd(e) {
				in.Thread = append(in.Thread, toPromptMessage(e))
			}
		}
	}
	for _, e := range r.d.Chat.RoomHistory(ctx, t.RoomID, limit) {
		if e.EventID == t.ReplyTo || inThread[e.EventID] || e.ThreadRoot != "" || isCmd(e) {
			continue
		}
		in.Room = append(in.Room, toPromptMessage(e))
	}
	return in
}

func toPromptMessage(e matrix.HistoryEntry) prompt.Message {
	return prompt.Message{ID: string(e.EventID), Sender: string(e.Sender), SenderName: e.SenderName, Body: e.Body, At: e.Timestamp, FromBot: e.FromBot}
}

// String implements fmt.Stringer for logs.
func (t Task) String() string {
	return fmt.Sprintf("task{room=%s trigger=%s requester=%s}", t.RoomID, t.Trigger, t.Requester)
}
