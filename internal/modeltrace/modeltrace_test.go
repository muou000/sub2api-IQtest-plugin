package modeltrace_test

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"local.sub2api/iqtest/internal/modeltrace"
)

func TestModelTraceGPTModels(t *testing.T) {
	t.Parallel()

	want := []string{
		"gpt-5.4", "gpt-5.5", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna",
		"gpt-6-astra", "gpt-6-sol", "gpt-6-luna",
	}
	models, err := modeltrace.ModelTraceGPTModels()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(models, want) {
		t.Fatalf("GPT model list = %v, want %v", models, want)
	}
}

func TestNewModelTraceChallenge(t *testing.T) {
	t.Parallel()

	challenge, err := modeltrace.NewModelTraceChallenge()
	if err != nil {
		t.Fatal(err)
	}
	if challenge.ExpectedCount < 292 || challenge.ExpectedCount > 332 {
		t.Fatalf("challenge count = %d, want 292..332", challenge.ExpectedCount)
	}
	want := fmt.Sprintf("%d 个 1 到 355（含端点）的整数", challenge.ExpectedCount)
	if !strings.Contains(challenge.Prompt, want) {
		t.Fatalf("challenge prompt %q is missing %q", challenge.Prompt, want)
	}
}

func TestModelTracePredict(t *testing.T) {
	t.Parallel()

	// These synthetic values exercise both ends of the valid range, outlier
	// filtering, and selecting the longest run across alphabetic separators.
	text := "300 numbers: " + strings.Repeat("1, 355, 23, 82, 167, 16, 211, 66, 90, 349, ", 29) + "0, 356. End: 42."
	prediction, err := modeltrace.ModelTracePredict(text, 300)
	if err != nil {
		t.Fatal(err)
	}
	if prediction.ParsedCount != 290 {
		t.Errorf("parsed count = %d, want 290", prediction.ParsedCount)
	}
	// This is the result from the pinned Go port. GPT request choices do
	// not limit the scorer, which uses every candidate in the bank.
	if prediction.Model != "claude-opus-5-5" {
		t.Errorf("model = %q, want claude-opus-5-5", prediction.Model)
	}
	const wantProbability = 0.75040905480272035
	if math.IsNaN(prediction.Probability) || math.Abs(prediction.Probability-wantProbability) > 1e-12 {
		t.Errorf("score = %.17g, want %.17g", prediction.Probability, wantProbability)
	}
}

func TestModelTracePredictMinimumCount(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		expectedCount int
		minimum       int
	}{
		{name: "absolute_minimum", minimum: 80},
		{name: "rounded_challenge_minimum", expectedCount: 301, minimum: 166},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, count := range []int{tc.minimum - 1, tc.minimum} {
				prediction, err := modeltrace.ModelTracePredict(strings.Repeat("77, ", count), tc.expectedCount)
				if count < tc.minimum {
					if err == nil || err.Error() != "insufficient_numbers" || prediction.Model != "" || prediction.Probability != 0 {
						t.Errorf("count %d: prediction = %+v, error = %v, want insufficient_numbers and no model or score", count, prediction, err)
					}
				} else if err != nil {
					t.Errorf("count %d: prediction at minimum failed: %v", count, err)
				}
				if prediction.ParsedCount != count {
					t.Errorf("count %d: parsed count = %d", count, prediction.ParsedCount)
				}
			}
		})
	}
}
