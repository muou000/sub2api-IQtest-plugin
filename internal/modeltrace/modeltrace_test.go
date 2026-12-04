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
		"gpt-6.1-sol", "gpt-6.1-terra", "gpt-6.2-astra", "gpt-6.2-sol",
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
	if challenge.ExpectedCount < 308 || challenge.ExpectedCount > 342 {
		t.Fatalf("challenge count = %d, want 308..342", challenge.ExpectedCount)
	}
	want := fmt.Sprintf("%d 个", challenge.ExpectedCount)
	if !strings.Contains(challenge.Prompt, want) || !strings.Contains(challenge.Prompt, "355") {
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
	if prediction.Model != "claude-opus-5-5" || prediction.Accepted || prediction.RejectReason != "outside_library_or_incompatible" {
		t.Errorf("unexpected open-set decision %+v", prediction)
	}
	const wantProbability = 0.022691339199005615
	if math.IsNaN(prediction.Probability) || math.Abs(prediction.Probability-wantProbability) > 1e-12 {
		t.Errorf("score = %.17g, want %.17g", prediction.Probability, wantProbability)
	}
}

func TestModelTracePredictGPT62(t *testing.T) {
	// Reference row gpt-6.2-sol__query-01__low from the pinned upstream
	// data/gpt_reference.jsonl. The expected result comes from the upstream JS API.
	const text = "[187,42,316,91,253,117,8,294,203,66,349,154,27,236,104,321,79,186,264,13,142,308,58,219,95,341,173,224,37,281,122,16,267,199,304,73,155,331,48,208,285,131,6,247,102,168,354,55,231,89,310,193,26,147,272,114,338,63,216,179,35,297,161,81,259,11,206,314,137,50,223,98,347,189,30,276,145,70,325,117,252,44,165,288,96,213,7,330,184,119,301,60,240,152,283,19,339,106,197,83,268,141,33,315,175,248,57,292,127,204,10,232,88,350,159,61,277,212,134,320,46,180,261,101,17,305,193,78,244,125,343,66,156,289,24,214,109,332,169,53,295,140,227,38,201,271,112,4,347,85,148,309,194,69,254,30,220,163,282,97,12,336,118,265,51,181,302,136,237,75,286,22,170,348,107,245,64,159,317,207,90,278,41,130,322,116,177,249,15,230,144,300,68,211,34,274,157,345,99,183,56,262,121,312,188,29,234,80,327,151,47,217,298,103,174,257,9,133]"
	prediction, err := modeltrace.ModelTracePredict(text, 218)
	if err != nil {
		t.Fatal(err)
	}
	if !prediction.Accepted || prediction.Model != "gpt-6.2-sol" || prediction.ParsedCount != 218 || prediction.RejectReason != "" {
		t.Errorf("unexpected GPT-6.2 V6 result %+v", prediction)
	}
	const wantProbability = 0.9985964566781527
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
