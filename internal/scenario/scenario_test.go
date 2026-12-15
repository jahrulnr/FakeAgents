package scenario_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jahrulnr/fakeagents/internal/duration"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

func TestNamedScenariosDoNotMatchAutomatically(t *testing.T) {
	set, err := scenario.Compile([]scenario.Spec{{
		Name:  "billing",
		Match: scenario.Match{Triggers: []string{"billing"}},
		Respond: scenario.Respond{
			Type:  scenario.TypeError,
			Error: &scenario.ErrorSpec{Preset: "billing"},
		},
	}})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if _, ok := set.Match(&scenario.Context{Provider: "openai"}); ok {
		t.Fatal("named-only scenario must not match automatically")
	}
	compiled, ok := set.Lookup("BILLING")
	if !ok || compiled.Name() != "billing" {
		t.Fatal("trigger lookup is case insensitive")
	}
}

func TestMatchByModelHeaderAndJSON(t *testing.T) {
	set, err := scenario.Compile([]scenario.Spec{
		{
			Name: "specific",
			Match: scenario.Match{
				Providers:  []string{"openai"},
				Models:     []string{"gpt-5*"},
				Headers:    map[string]string{"X-Test": "yes"},
				JSONEquals: map[string]any{"reasoning.effort": "high"},
				Stream:     new(true),
			},
			Respond: scenario.Respond{Type: scenario.TypeText},
		},
	})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	ctx := &scenario.Context{
		Provider: "openai",
		Model:    "gpt-5.1",
		Stream:   true,
		Headers:  mapHeader("X-Test", "yes"),
		Raw:      map[string]any{"reasoning": map[string]any{"effort": "high"}},
	}
	compiled, ok := set.Match(ctx)
	if !ok || compiled.Name() != "specific" {
		t.Fatal("expected specific scenario to match")
	}
	ctx.Headers = mapHeader("X-Test", "no")
	if _, ok := set.Match(ctx); ok {
		t.Fatal("header mismatch must not match")
	}
}

func TestPriorityOrder(t *testing.T) {
	set, err := scenario.Compile([]scenario.Spec{
		{Name: "low", Match: scenario.Match{Providers: []string{"openai"}}, Priority: 1},
		{Name: "high", Match: scenario.Match{Providers: []string{"openai"}}, Priority: 10},
	})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	compiled, ok := set.Match(&scenario.Context{Provider: "openai"})
	if !ok || compiled.Name() != "high" {
		t.Fatalf("expected high priority, got %v", compiled)
	}
}

func TestDuplicateNamesRejected(t *testing.T) {
	_, err := scenario.Compile([]scenario.Spec{
		{Name: "a", Respond: scenario.Respond{Type: scenario.TypeText}},
		{Name: "a", Respond: scenario.Respond{Type: scenario.TypeText}},
	})
	if err == nil {
		t.Fatal("expected duplicate name error")
	}
}

func TestUnknownPresetRejected(t *testing.T) {
	_, err := scenario.Compile([]scenario.Spec{{
		Name:    "bad",
		Respond: scenario.Respond{Type: scenario.TypeError, Error: &scenario.ErrorSpec{Preset: "nope"}},
	}})
	if err == nil {
		t.Fatal("expected unknown preset error")
	}
}

func TestProbabilityIsDeterministicWithRNG(t *testing.T) {
	set, err := scenario.Compile([]scenario.Spec{{
		Name:    "half",
		Match:   scenario.Match{Probability: 0.5},
		Respond: scenario.Respond{Type: scenario.TypeText},
	}})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	ctx := &scenario.Context{Provider: "openai", Random: seeded(42)}
	matches := 0
	for range 200 {
		if _, ok := set.Match(ctx); ok {
			matches++
		}
	}
	if matches < 60 || matches > 140 {
		t.Fatalf("probability distribution looks wrong: %d/200", matches)
	}
}

//go:fix inline
func boolPtr(value bool) *bool { return new(value) }

func TestScriptedStepsValidation(t *testing.T) {
	index := 0
	valid := scenario.Spec{
		Name: "valid-steps",
		Respond: scenario.Respond{
			Steps: []scenario.Respond{
				{ToolCalls: []scenario.ToolCallSpec{{ToolIndex: &index}}},
				{Text: "final"},
			},
		},
	}
	if _, err := scenario.Compile([]scenario.Spec{valid}); err != nil {
		t.Fatalf("valid steps rejected: %v", err)
	}

	bad := scenario.Spec{
		Name:    "bad-step",
		Respond: scenario.Respond{Steps: []scenario.Respond{{ToolCalls: []scenario.ToolCallSpec{{}}}}},
	}
	if _, err := scenario.Compile([]scenario.Spec{bad}); err == nil {
		t.Fatal("empty tool call in step should be rejected")
	}

	nested := scenario.Spec{
		Name: "nested",
		Respond: scenario.Respond{
			Steps: []scenario.Respond{{Steps: []scenario.Respond{{Text: "nested"}}}},
		},
	}
	if _, err := scenario.Compile([]scenario.Spec{nested}); err == nil {
		t.Fatal("nested steps should be rejected")
	}
}

func TestEffectiveType(t *testing.T) {
	if got := (scenario.Respond{ToolCalls: []scenario.ToolCallSpec{{Name: "x"}}}).EffectiveType(); got != scenario.TypeToolCall {
		t.Fatalf("tool call type = %q", got)
	}
	if got := (scenario.Respond{RawJSON: "{}"}).EffectiveType(); got != scenario.TypeRaw {
		t.Fatalf("raw type = %q", got)
	}
	if got := (scenario.Respond{}).EffectiveType(); got != scenario.TypeText {
		t.Fatalf("default type = %q", got)
	}
}

func TestEmbeddingRerankValidation(t *testing.T) {
	valid := scenario.Spec{
		Name: "valid-modality-overrides",
		Respond: scenario.Respond{
			Embedding: &scenario.EmbeddingSpec{Vectors: map[string][]float64{"*": {0.1}, "0": {0.2, 0.3}}},
			Rerank:    &scenario.RerankSpec{Scores: map[string]float64{"*": 0.5, "2": 1}, Order: []int{2, 0}},
		},
	}
	if _, err := scenario.Compile([]scenario.Spec{valid}); err != nil {
		t.Fatalf("valid modality overrides rejected: %v", err)
	}

	for _, tc := range []struct {
		name    string
		respond scenario.Respond
		want    string
	}{
		{
			"bad vector key",
			scenario.Respond{Embedding: &scenario.EmbeddingSpec{Vectors: map[string][]float64{"x": {0.1}}}},
			"respond.embedding.vectors[x] must be a non-negative index",
		},
		{
			"empty vector",
			scenario.Respond{Embedding: &scenario.EmbeddingSpec{Vectors: map[string][]float64{"0": {}}}},
			"respond.embedding.vectors[0] must contain at least one value",
		},
		{
			"score out of range",
			scenario.Respond{Rerank: &scenario.RerankSpec{Scores: map[string]float64{"0": 1.1}}},
			"respond.rerank.scores[0] must be finite and between 0 and 1",
		},
		{
			"duplicate order",
			scenario.Respond{Rerank: &scenario.RerankSpec{Order: []int{1, 1}}},
			"respond.rerank.order[1] must be unique",
		},
		{
			"nested step validation",
			scenario.Respond{Steps: []scenario.Respond{{Embedding: &scenario.EmbeddingSpec{Vectors: map[string][]float64{"-1": {0.1}}}}}},
			"respond.steps[0].embedding.vectors[-1] must be a non-negative index",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := scenario.Compile([]scenario.Spec{{Name: "bad", Respond: tc.respond}})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}

func TestJobValidation(t *testing.T) {
	expires := duration.Duration(time.Second)
	valid := scenario.Spec{
		Name: "valid-job",
		Respond: scenario.Respond{Job: &scenario.JobSpec{
			States: []string{"pending", "in_progress", "completed"}, Error: "failed", Progress: []float64{0, 50, 100}, ExpiresIn: &expires,
		}},
	}
	if _, err := scenario.Compile([]scenario.Spec{valid}); err != nil {
		t.Fatalf("valid job override rejected: %v", err)
	}

	for _, tc := range []struct {
		name string
		job  *scenario.JobSpec
		want string
	}{
		{"empty states", &scenario.JobSpec{}, "respond.job.states must not be empty"},
		{"bad state", &scenario.JobSpec{States: []string{"running"}}, "respond.job.states[0] must be a valid job status"},
		{"progress length", &scenario.JobSpec{States: []string{"pending", "completed"}, Progress: []float64{1}}, "respond.job.progress length must match states"},
		{"negative expiry", &scenario.JobSpec{States: []string{"completed"}, ExpiresIn: durationPtr(-time.Second)}, "respond.job.expires_in must be >= 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := scenario.Compile([]scenario.Spec{{Name: "bad-job", Respond: scenario.Respond{Job: tc.job}}})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}

	nested := scenario.Spec{Name: "nested-job", Respond: scenario.Respond{Steps: []scenario.Respond{{Job: &scenario.JobSpec{}}}}}
	if _, err := scenario.Compile([]scenario.Spec{nested}); err == nil || !strings.Contains(err.Error(), "respond.steps[0].job.states") {
		t.Fatalf("nested job validation missing: %v", err)
	}
}

func durationPtr(value time.Duration) *duration.Duration {
	out := duration.Duration(value)
	return &out
}
