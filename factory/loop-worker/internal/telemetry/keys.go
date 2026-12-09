// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package telemetry

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/workflow"
)

// keyProcessor stamps the correlation keys on every span the Temporal interceptor starts, from the workflow id
// attribute it already sets. Spans that do not name a workflow keep the keys they were given.
type keyProcessor struct{}

func (keyProcessor) OnStart(_ context.Context, s sdktrace.ReadWriteSpan) {
	var wid, rid string
	have := map[attribute.Key]bool{}
	for _, a := range s.Attributes() {
		have[a.Key] = true
		switch a.Key {
		case "temporalWorkflowID":
			wid = a.Value.AsString()
		case "temporalRunID":
			rid = a.Value.AsString()
		}
	}
	if have["spike.repo"] {
		return
	}
	k := ParseWorkflowID(wid)
	k.Run = rid
	s.SetAttributes(k.Attrs()...)
}
func (keyProcessor) OnEnd(sdktrace.ReadOnlySpan)      {}
func (keyProcessor) Shutdown(context.Context) error   { return nil }
func (keyProcessor) ForceFlush(context.Context) error { return nil }

// keyInterceptor wraps the Temporal tracing interceptor and adds the correlation keys to every log record a
// workflow or an activity writes through the SDK logger.
type keyInterceptor struct {
	interceptor.InterceptorBase
	next interceptor.Interceptor
}

func (k *keyInterceptor) InterceptClient(n interceptor.ClientOutboundInterceptor) interceptor.ClientOutboundInterceptor {
	return k.next.InterceptClient(n)
}

func (k *keyInterceptor) InterceptWorkflow(ctx workflow.Context, n interceptor.WorkflowInboundInterceptor) interceptor.WorkflowInboundInterceptor {
	return &wfIn{WorkflowInboundInterceptorBase: interceptor.WorkflowInboundInterceptorBase{Next: k.next.InterceptWorkflow(ctx, n)}}
}

func (k *keyInterceptor) InterceptActivity(ctx context.Context, n interceptor.ActivityInboundInterceptor) interceptor.ActivityInboundInterceptor {
	return &actIn{ActivityInboundInterceptorBase: interceptor.ActivityInboundInterceptorBase{Next: k.next.InterceptActivity(ctx, n)}}
}

type wfIn struct {
	interceptor.WorkflowInboundInterceptorBase
}

func (w *wfIn) Init(out interceptor.WorkflowOutboundInterceptor) error {
	return w.Next.Init(&wfOut{WorkflowOutboundInterceptorBase: interceptor.WorkflowOutboundInterceptorBase{Next: out}})
}

type wfOut struct {
	interceptor.WorkflowOutboundInterceptorBase
}

func (w *wfOut) GetLogger(ctx workflow.Context) log.Logger {
	info := workflow.GetInfo(ctx)
	k := ParseWorkflowID(info.WorkflowExecution.ID)
	k.Run = info.WorkflowExecution.RunID
	return log.With(w.Next.GetLogger(ctx), k.Slog()...)
}

type actIn struct {
	interceptor.ActivityInboundInterceptorBase
}

func (a *actIn) Init(out interceptor.ActivityOutboundInterceptor) error {
	return a.Next.Init(&actOut{ActivityOutboundInterceptorBase: interceptor.ActivityOutboundInterceptorBase{Next: out}})
}

type actOut struct {
	interceptor.ActivityOutboundInterceptorBase
}

func (a *actOut) GetLogger(ctx context.Context) log.Logger {
	info := activity.GetInfo(ctx)
	k := ParseWorkflowID(info.WorkflowExecution.ID)
	k.Run = info.WorkflowExecution.RunID
	return log.With(a.Next.GetLogger(ctx), k.Slog()...)
}
