package modeltrace

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"

	_ "embed"

	"github.com/dop251/goja"
)

const (
	modelTraceDimension = 355
	maxParsedNumbers    = 1024
)

//go:embed modeltrace_v6_unified_bank.json
var embeddedModelTraceBank string

//go:embed modeltrace_v6_fingerprint.js
var embeddedFingerprintCore string

var (
	modelTraceNumbers = regexp.MustCompile(`[0-9]+`)
	moduleExports     = regexp.MustCompile(`(?m)^export `)

	ErrInsufficientNumbers = errors.New("insufficient_numbers")
	ErrExcessNumbers       = errors.New("excess_numbers")
)

type modelTraceModel struct {
	ID     string `json:"id"`
	Family string `json:"family"`
}

type modelTraceBank struct {
	Schema   string            `json:"schema"`
	Models   []modelTraceModel `json:"models"`
	Portable struct {
		Schema  string   `json:"schema"`
		Count   int      `json:"M"`
		Sources []string `json:"present_sources"`
	} `json:"v6_portable"`
}

// ModelTracePrediction describes the leading candidate for a single response.
// Probability is the V6 absolute probability including the unknown-source alternative.
// Accepted records whether the candidate passed the upstream selective decision.
type ModelTracePrediction struct {
	Model        string
	Probability  float64
	ParsedCount  int
	Accepted     bool
	RejectReason string
}

var loadModelTraceBank = sync.OnceValues(func() (*modelTraceBank, error) {
	var bank modelTraceBank
	if err := json.Unmarshal([]byte(embeddedModelTraceBank), &bank); err != nil {
		return nil, err
	}
	if bank.Schema != "absolute-dominance-v6-bank" || bank.Portable.Schema != "absolute_dominance_v6.portable.1" ||
		len(bank.Models) == 0 || len(bank.Models) != bank.Portable.Count || len(bank.Models) != len(bank.Portable.Sources) {
		return nil, errors.New("invalid ModelTrace V6 bank schema")
	}
	seen := make(map[string]bool, len(bank.Models))
	for index, model := range bank.Models {
		if model.ID == "" || model.ID != bank.Portable.Sources[index] || seen[model.ID] {
			return nil, errors.New("invalid ModelTrace V6 model order")
		}
		seen[model.ID] = true
	}
	return &bank, nil
})

// ModelTraceGPTModels lists the enrolled GPT model IDs in bank order.
func ModelTraceGPTModels() ([]string, error) {
	bank, err := loadModelTraceBank()
	if err != nil {
		return nil, err
	}
	models := make([]string, 0, len(bank.Models))
	for _, model := range bank.Models {
		if model.Family == "gpt" {
			models = append(models, model.ID)
		}
	}
	return models, nil
}

func modelTraceParseNumbers(text string) []int {
	matches := modelTraceNumbers.FindAllStringIndex(text, -1)
	var longest, current []int
	previousEnd := 0
	for _, match := range matches {
		separator := text[previousEnd:match[0]]
		if len(current) > 0 && strings.IndexFunc(separator, unicode.IsLetter) >= 0 {
			if len(current) > len(longest) {
				longest = current
			}
			current = nil
		}
		value, err := strconv.Atoi(text[match[0]:match[1]])
		if err == nil && value >= 1 && value <= modelTraceDimension {
			current = append(current, value)
		}
		previousEnd = match[1]
	}
	if len(current) > len(longest) {
		return current
	}
	return longest
}

var scoringProgram = sync.OnceValues(func() (*goja.Program, error) {
	// Goja executes scripts. Remove only the vendored module's export declarations.
	source := moduleExports.ReplaceAllLiteralString(embeddedFingerprintCore, "") + `
		const modelTraceDecodedBank = decodePortableBank(JSON.parse(modelTraceBankJSON).v6_portable);
		function scoreModelTrace(values) {
			return scoreV6PortablePacket([values], modelTraceDecodedBank);
		}
	`
	return goja.Compile("modeltrace_v6_fingerprint.js", source, true)
})

type scoringRuntime struct {
	runtime *goja.Runtime
	score   goja.Callable
}

// A runtime and its decoded bank are reused across requests. Individual Goja
// runtimes are confined to one scoring call at a time.
var scoringRuntimes sync.Pool

func newScoringRuntime() (*scoringRuntime, error) {
	program, err := scoringProgram()
	if err != nil {
		return nil, err
	}
	runtime := goja.New()
	uint8Array := runtime.Get("Uint8Array")
	decode := func(call goja.FunctionCall) goja.Value {
		data, err := base64.StdEncoding.DecodeString(call.Argument(0).String())
		if err != nil {
			panic(runtime.NewGoError(err))
		}
		value, err := runtime.New(uint8Array, runtime.ToValue(runtime.NewArrayBuffer(data)))
		if err != nil {
			panic(runtime.NewGoError(err))
		}
		return value
	}
	if err := runtime.Set("Buffer", map[string]any{"from": decode}); err != nil {
		return nil, err
	}
	if err := runtime.Set("modelTraceBankJSON", embeddedModelTraceBank); err != nil {
		return nil, err
	}
	if _, err := runtime.RunProgram(program); err != nil {
		return nil, err
	}
	if err := runtime.Set("modelTraceBankJSON", goja.Undefined()); err != nil {
		return nil, err
	}
	score, ok := goja.AssertFunction(runtime.Get("scoreModelTrace"))
	if !ok {
		return nil, errors.New("ModelTrace V6 scoring function is unavailable")
	}
	return &scoringRuntime{runtime: runtime, score: score}, nil
}

// ModelTracePredict scores a single response against the pinned upstream V6 bank.
func ModelTracePredict(text string, expectedCount int) (ModelTracePrediction, error) {
	if _, err := loadModelTraceBank(); err != nil {
		return ModelTracePrediction{}, err
	}
	numbers := modelTraceParseNumbers(text)
	prediction := ModelTracePrediction{ParsedCount: len(numbers)}
	minimum := 80
	if expectedCount > 0 {
		minimum = max(minimum, int(math.Ceil(float64(expectedCount)*0.55)))
	}
	if len(numbers) < minimum {
		return prediction, ErrInsufficientNumbers
	}
	if len(numbers) > maxParsedNumbers {
		return prediction, ErrExcessNumbers
	}

	engine, _ := scoringRuntimes.Get().(*scoringRuntime)
	if engine == nil {
		var err error
		engine, err = newScoringRuntime()
		if err != nil {
			return prediction, fmt.Errorf("initialize ModelTrace V6: %w", err)
		}
	}
	values := make([]any, len(numbers))
	for index, number := range numbers {
		values[index] = number
	}
	output, err := engine.score(goja.Undefined(), engine.runtime.NewArray(values...))
	if err != nil {
		return prediction, fmt.Errorf("score ModelTrace V6: %w", err)
	}
	defer scoringRuntimes.Put(engine)
	result := output.ToObject(engine.runtime)
	probability := result.Get("absolute_probability").ToFloat()
	if math.IsNaN(probability) || math.IsInf(probability, 0) || probability < 0 || probability > 1 {
		return prediction, errors.New("invalid ModelTrace V6 probability")
	}
	prediction.Model = result.Get("top_candidate").String()
	prediction.Probability = probability
	prediction.Accepted = result.Get("decision").String() == "accept"
	if reason := result.Get("reject_reason"); !goja.IsNull(reason) && !goja.IsUndefined(reason) {
		prediction.RejectReason = reason.String()
	}
	return prediction, nil
}
