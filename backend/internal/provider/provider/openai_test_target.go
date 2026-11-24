package provider

import (
	"context"
	"net/http"

	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// openai_test_target.go prepares OpenAI test runs and applies automatic client
// policy before credential execution. The target creates per-run headers for
// the selected User-Agent and originator, carries the requested text protocol,
// and sends preparation failures through the same event output as execution
// errors.

// openaiTestTarget retains an OpenAI executor and provider record for prepared
// probe execution.
type openaiTestTarget struct {
	executor *OpenAIProviderTest // shared OpenAI probe dependencies
	// record supplies credentials and routing throughout the test. The caller
	// keeps it stable until preparation, execution, and information reads finish.
	record *provider.Record
}

// Target binds the supplied record to this OpenAI executor and exposes a test
// handle. The handle retains the record for credential and routing reads, so
// callers keep it stable during the probe.
func (s *OpenAIProviderTest) Target(value *provider.Record) provider.TestTarget {
	return openaiTestTarget{executor: s, record: value}
}

// Information returns the retained OpenAI record's routing snapshot and
// configured protocol.
func (t openaiTestTarget) Information() provider.TestTargetInfo {
	return provider.TestTargetInfo{ProviderSnapshot: t.record.RoutingSnapshot(), APIProtocol: (provider.ProtocolTarget{Record: t.record}).GetAPIProtocol()}
}

// IQMappedModel 预检实际模型映射，阻止将图像等专用模型送入数字指纹题。
func (t openaiTestTarget) IQMappedModel(model string) string {
	return mappedTestModel(t.record, model)
}

func (t openaiTestTarget) Execute(ctx context.Context, request provider.PreparedTestRequest, sink provider.TestEventSink) error {
	if request.AuthObservation {
		ctx = upstream.WithHTTPUpstreamRedirectsDisabled(ctx)
		model, err := t.scheduledAuthModel(ctx, request.Model)
		if err != nil {
			return err
		}
		request.Model = model
	}
	headers := make(http.Header)
	headers.Set("User-Agent", request.UserAgent)
	headers.Set("originator", request.Originator)
	run := NewTestRun(ctx, headers, sink)
	run.GroupID = request.GroupID
	run.FullAnswer = request.FullAnswer
	run.SVGAnswer = request.SVGAnswer
	run.IQMode = request.IQMode
	run.ReasoningEffort = request.ReasoningEffort
	defer run.Cancel()
	run.Automatic = request.Automatic
	run.RequestedProtocol = provider.TextProtocol(request.Protocol)
	// The executor's existing text selector uses legacy provider spellings. Map
	// the resolved upstream identity here so provider defaults cannot replace it.
	switch request.ProtocolRoute.UpstreamProtocol {
	case "openai_responses":
		run.RequestedProtocol = provider.TextProtocolResponses
	case "openai_chat_completions":
		run.RequestedProtocol = provider.TextProtocolChatCompletions
	}
	if t.executor.Prepare != nil {
		if err := t.executor.Prepare(run, t.record); err != nil {
			return run.Result((TestStreamOutput{}).Error(run, err.Error()))
		}
	}
	return run.Result(t.executor.Execute(run, t.record, request.Model, request.Prompt, request.Mode, request.TestType))
}

// scheduledAuthModel 在发出请求前确定本次复检使用的文字模型。
func (t openaiTestTarget) scheduledAuthModel(ctx context.Context, requested string) (string, error) {
	defaults := ModelDefaults()
	rules := ModelRules(t.record)
	allowed := func(model string) bool {
		return provider.SupportsStateProbeModel(t.IQMappedModel(model)) && t.record.SupportsModel(ctx, model, defaults, rules)
	}
	if requested != "" {
		if allowed(requested) {
			return requested, nil
		}
		return "", provider.ErrIQUnsupported
	}
	if preferred := provider.DefaultOpenAITestModel(t.record, defaults, rules); allowed(preferred) {
		return preferred, nil
	}
	for _, model := range t.record.GetConfiguredRequestModels(defaults) {
		if allowed(model) {
			return model, nil
		}
	}
	return "", provider.ErrIQUnsupported
}
