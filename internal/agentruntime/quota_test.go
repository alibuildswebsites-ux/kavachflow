package agentruntime

import (
	"context"
	"iter"
	"testing"

	"google.golang.org/adk/v2/model"
)

type countingModel struct{ calls int }

func (m *countingModel) Name() string { return "fake" }
func (m *countingModel) GenerateContent(context.Context, *model.LLMRequest, bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		m.calls++
		yield(&model.LLMResponse{}, nil)
	}
}

func TestQuotaModelBlocksDispatchWhenDenied(t *testing.T) {
	inner := &countingModel{}
	quota := quotaModel{inner: inner, allow: func(estimated int) bool { return false }}
	var gotErr error
	for _, err := range quota.GenerateContent(context.Background(), &model.LLMRequest{}, false) {
		gotErr = err
	}
	if gotErr == nil {
		t.Fatal("expected quota rejection")
	}
	if inner.calls != 0 {
		t.Fatalf("underlying model called %d times", inner.calls)
	}
}
