// Package observability provides Prometheus metrics, the health server and
// logger construction.
package observability

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// Metrics groups kith's Prometheus collectors.
type Metrics struct {
	Registry *prometheus.Registry

	EventsReceived  *prometheus.CounterVec
	TasksTotal      *prometheus.CounterVec
	TaskDuration    prometheus.Histogram
	ModelCalls      *prometheus.CounterVec
	ModelTokens     *prometheus.CounterVec
	ModelCostMicros *prometheus.CounterVec
	ToolCalls       *prometheus.CounterVec
	Approvals       *prometheus.CounterVec
	BudgetRefusals  *prometheus.CounterVec
	SyncFailures    prometheus.Counter
	DecryptFailures prometheus.Counter
	AmbientDecision *prometheus.CounterVec
	ScheduledRuns   *prometheus.CounterVec
	PIIFilterErrors prometheus.Counter
	ActiveTasks     prometheus.Gauge
}

// NewMetrics registers every collector on a fresh registry.
func NewMetrics() *Metrics {
	r := prometheus.NewRegistry()
	r.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	f := func(c prometheus.Collector) { r.MustRegister(c) }
	m := &Metrics{Registry: r}
	m.EventsReceived = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kith_events_received_total", Help: "Matrix events received, by type."}, []string{"type"})
	m.TasksTotal = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kith_tasks_total", Help: "Agent tasks, by trigger and outcome."}, []string{"trigger", "outcome"})
	m.TaskDuration = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "kith_task_duration_seconds", Help: "Agent task wall time.", Buckets: prometheus.ExponentialBuckets(0.5, 2, 12)})
	m.ModelCalls = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kith_model_calls_total", Help: "Model API calls, by model and outcome."}, []string{"model", "outcome"})
	m.ModelTokens = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kith_model_tokens_total", Help: "Tokens used, by model and kind."}, []string{"model", "kind"})
	m.ModelCostMicros = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kith_model_cost_microusd_total", Help: "Estimated spend in micro-USD, by model."}, []string{"model"})
	m.ToolCalls = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kith_tool_calls_total", Help: "MCP tool calls, by server, class and outcome."}, []string{"server", "class", "outcome"})
	m.Approvals = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kith_approvals_total", Help: "Write-tool approval requests, by outcome."}, []string{"outcome"})
	m.BudgetRefusals = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kith_budget_refusals_total", Help: "Requests refused because a cap was hit, by scope."}, []string{"scope"})
	m.SyncFailures = prometheus.NewCounter(prometheus.CounterOpts{Name: "kith_sync_failures_total", Help: "Failed /sync requests."})
	m.DecryptFailures = prometheus.NewCounter(prometheus.CounterOpts{Name: "kith_decrypt_failures_total", Help: "Events that could not be decrypted."})
	m.AmbientDecision = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kith_ambient_decisions_total", Help: "Ambient-mode decisions."}, []string{"decision"})
	m.ScheduledRuns = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kith_scheduled_runs_total", Help: "Scheduled task runs, by outcome."}, []string{"outcome"})
	m.PIIFilterErrors = prometheus.NewCounter(prometheus.CounterOpts{Name: "kith_pii_filter_errors_total", Help: "PII filter failures (each one blocked a model call)."})
	m.ActiveTasks = prometheus.NewGauge(prometheus.GaugeOpts{Name: "kith_active_tasks", Help: "Agent tasks currently running."})
	for _, c := range []prometheus.Collector{m.EventsReceived, m.TasksTotal, m.TaskDuration, m.ModelCalls, m.ModelTokens, m.ModelCostMicros, m.ToolCalls, m.Approvals, m.BudgetRefusals, m.SyncFailures, m.DecryptFailures, m.AmbientDecision, m.ScheduledRuns, m.PIIFilterErrors, m.ActiveTasks} {
		f(c)
	}
	return m
}
