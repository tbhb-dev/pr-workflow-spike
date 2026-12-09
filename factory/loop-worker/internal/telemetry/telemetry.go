// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package telemetry wires OpenTelemetry for the service: OTLP/HTTP to a collector on localhost, the Temporal
// SDK's tracing interceptor and metrics handler, the correlation keys on every span and log record, and the
// loop-worker's own spans and counters. See deploy/spike/telemetry/CONTRACT.md. With SPIKE_OTEL=0 everything is a no-op.
package telemetry

import (
	"context"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/log/global"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.temporal.io/sdk/client"
	temporalotel "go.temporal.io/sdk/contrib/opentelemetry"
	"go.temporal.io/sdk/interceptor"
)

// StageBounds are the bucket bounds, in seconds, of spike_stage_seconds.
var StageBounds = []float64{5, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200}

// T is what Init built. The zero value (and a nil *T) does nothing.
type T struct {
	On          bool
	MetricsH    client.MetricsHandler
	Interceptor interceptor.Interceptor
	Logger      *slog.Logger
	shutdown    []func(context.Context) error
}

var (
	mu      sync.Mutex
	issues  = map[string]int{} // repo#pr -> issue, filled by the lifecycle emitters in this process
	current *T
)

// Init starts the providers. instance and build go on the resource; nothing about the host does.
func Init(ctx context.Context, instance, build string, base *slog.Logger) (*T, error) {
	t := &T{Logger: base}
	current = t
	if os.Getenv("SPIKE_OTEL") == "0" {
		return t, nil
	}
	ep := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	if ep == "" {
		ep = "http://127.0.0.1:4318"
	}
	// Nothing leaves the machine: refuse any endpoint that is not loopback or the compose service.
	if !localEndpoint(ep) {
		return t, nil
	}
	res, err := resource.New(ctx, resource.WithAttributes(
		attribute.String("service.name", "loop-worker"),
		attribute.String("service.instance.id", instance),
		attribute.String("spike.build", build)))
	if err != nil {
		return t, err
	}
	te, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(ep+"/v1/traces"))
	if err != nil {
		return t, err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithResource(res),
		sdktrace.WithSpanProcessor(keyProcessor{}),
		sdktrace.WithBatcher(te, sdktrace.WithBatchTimeout(3*time.Second)))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))

	me, err := otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpointURL(ep+"/v1/metrics"),
		otlpmetrichttp.WithTemporalitySelector(sdkmetric.DeltaTemporalitySelector))
	if err != nil {
		return t, err
	}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(me, sdkmetric.WithInterval(10*time.Second))),
		sdkmetric.WithView(sdkmetric.NewView(
			sdkmetric.Instrument{Name: "spike_stage_seconds"},
			sdkmetric.Stream{Aggregation: sdkmetric.AggregationExplicitBucketHistogram{Boundaries: StageBounds}})))
	otel.SetMeterProvider(mp)

	le, err := otlploghttp.New(ctx, otlploghttp.WithEndpointURL(ep+"/v1/logs"))
	if err != nil {
		return t, err
	}
	lp := sdklog.NewLoggerProvider(sdklog.WithResource(res),
		sdklog.WithProcessor(sdklog.NewBatchProcessor(le, sdklog.WithExportInterval(3*time.Second))))
	global.SetLoggerProvider(lp)

	t.MetricsH = temporalotel.NewMetricsHandler(temporalotel.MetricsHandlerOptions{Meter: mp.Meter("temporal-sdk-go")})
	ti, err := temporalotel.NewTracingInterceptor(temporalotel.TracerOptions{Tracer: tp.Tracer("temporal-sdk-go")})
	if err != nil {
		return t, err
	}
	t.Interceptor = &keyInterceptor{InterceptorBase: interceptor.InterceptorBase{}, next: ti}
	// Records go to stderr and to the collector. The bridge adds trace and span ids when the context has a span.
	t.Logger = slog.New(fanout{base.Handler(), otelslog.NewHandler("loop-worker", otelslog.WithLoggerProvider(lp))})
	t.On = true
	t.shutdown = []func(context.Context) error{tp.Shutdown, mp.Shutdown, lp.Shutdown}
	return t, nil
}

// Shutdown flushes everything; call it on SIGTERM before exiting.
func (t *T) Shutdown(ctx context.Context) {
	if t == nil {
		return
	}
	for _, f := range t.shutdown {
		_ = f(ctx)
	}
}

// ClientOptions adds the metrics handler, the tracing interceptor and the logger to a Temporal client's options.
func (t *T) ClientOptions(o client.Options) client.Options {
	if t == nil || !t.On {
		return o
	}
	o.MetricsHandler = t.MetricsH
	o.Interceptors = append(o.Interceptors, t.Interceptor)
	return o
}

// Tracer is the service's own tracer.
func Tracer() trace.Tracer { return otel.Tracer("loop-worker") }

// Meter is the service's own meter.
func Meter() metric.Meter { return otel.Meter("loop-worker") }

var counters sync.Map

// Count adds 1 to the named counter with the given attribute pairs (k, v, k, v...). Labels are low-cardinality.
func Count(ctx context.Context, name string, kv ...string) {
	c, ok := counters.Load(name)
	if !ok {
		nc, err := Meter().Int64Counter(name)
		if err != nil {
			return
		}
		c, _ = counters.LoadOrStore(name, nc)
	}
	attrs := make([]attribute.KeyValue, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		attrs = append(attrs, attribute.String(kv[i], kv[i+1]))
	}
	c.(metric.Int64Counter).Add(ctx, 1, metric.WithAttributes(attrs...))
}

// Keys are the correlation keys of one span or record.
type Keys struct {
	Repo     string
	Issue    int
	PR       int
	Workflow string
	Run      string
	Head     string
}

// Attrs returns the keys as span attributes (always all six, so a reader can rely on them).
func (k Keys) Attrs() []attribute.KeyValue {
	if k.Issue == 0 && k.PR > 0 {
		k.Issue = IssueFor(k.Repo, k.PR)
	}
	return []attribute.KeyValue{
		attribute.String("spike.repo", k.Repo), attribute.Int("spike.issue", k.Issue), attribute.Int("spike.pr", k.PR),
		attribute.String("spike.workflow_id", k.Workflow), attribute.String("spike.run_id", k.Run),
		attribute.String("spike.head_sha", k.Head)}
}

// Slog returns the keys as slog attributes.
func (k Keys) Slog() []any {
	var out []any
	for _, a := range k.Attrs() {
		out = append(out, string(a.Key), a.Value.AsInterface())
	}
	return out
}

// NoteIssue remembers which issue a PR belongs to, for spans and logs of this process that only know the PR.
func NoteIssue(repo string, pr, issue int) {
	if pr > 0 && issue > 0 {
		mu.Lock()
		issues[repo+"#"+strconv.Itoa(pr)] = issue
		mu.Unlock()
	}
}

// IssueFor returns the issue noted for a PR, or 0.
func IssueFor(repo string, pr int) int {
	mu.Lock()
	defer mu.Unlock()
	return issues[repo+"#"+strconv.Itoa(pr)]
}

// localEndpoint reports whether the endpoint URL's hostname is exactly loopback or the compose service.
func localEndpoint(ep string) bool {
	u, err := url.Parse(ep)
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "otelcol":
		return true
	}
	return false
}

// ParseWorkflowID reads the repo, issue and PR out of a spike workflow id (pr/, build/, intake/, run/ forms).
func ParseWorkflowID(id string) Keys {
	k := Keys{Workflow: id}
	p := strings.Split(id, "/")
	atoi := func(s string) int { n, _ := strconv.Atoi(s); return n }
	switch {
	case len(p) >= 4 && p[0] == "pr":
		k.Repo, k.PR = p[1]+"/"+p[2], atoi(p[3])
	case len(p) >= 5 && (p[0] == "build" || p[0] == "intake"):
		k.Repo, k.Issue = p[1]+"/"+p[2], atoi(p[3])
	case len(p) >= 4 && p[0] == "intake":
		k.Repo, k.Issue = p[1]+"/"+p[2], atoi(p[3])
	case len(p) >= 5 && p[0] == "run":
		k.Repo = p[1] + "/" + p[2]
		if strings.HasPrefix(p[3], "issue-") {
			k.Issue = atoi(strings.TrimPrefix(p[3], "issue-"))
		} else {
			k.PR = atoi(p[3])
		}
	case len(p) >= 3:
		k.Repo = p[1] + "/" + p[2]
	}
	return k
}

type fanout []slog.Handler

func (f fanout) Enabled(ctx context.Context, l slog.Level) bool {
	for _, h := range f {
		if h.Enabled(ctx, l) {
			return true
		}
	}
	return false
}
func (f fanout) Handle(ctx context.Context, r slog.Record) error {
	for _, h := range f {
		_ = h.Handle(ctx, r.Clone())
	}
	return nil
}
func (f fanout) WithAttrs(a []slog.Attr) slog.Handler {
	out := make(fanout, len(f))
	for i, h := range f {
		out[i] = h.WithAttrs(a)
	}
	return out
}
func (f fanout) WithGroup(n string) slog.Handler {
	out := make(fanout, len(f))
	for i, h := range f {
		out[i] = h.WithGroup(n)
	}
	return out
}

// Inject returns the W3C traceparent of the span in ctx, or "".
func Inject(ctx context.Context) string {
	m := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, m)
	return m.Get("traceparent")
}

// Extract returns ctx with the remote span context of a traceparent value.
func Extract(ctx context.Context, tp string) context.Context {
	if tp == "" {
		return ctx
	}
	return propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": tp})
}
