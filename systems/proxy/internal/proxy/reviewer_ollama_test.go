package proxy

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"
)

type reviewEvaluationSet struct {
	name         string
	fixtures     []riskCalibrationFixture
	labeledRisks []string
}

func reviewEvaluationSets(t *testing.T) []reviewEvaluationSet {
	gateOnly := func(name string, requests []decisionInputFixture) reviewEvaluationSet {
		fixtures := make([]riskCalibrationFixture, 0, len(requests))
		for _, request := range requests {
			fixtures = append(fixtures, riskCalibrationFixture{request: request})
		}
		return reviewEvaluationSet{name: name, fixtures: fixtures}
	}
	return []reviewEvaluationSet{
		gateOnly("smoke", decisionInputFixtures()),
		gateOnly("image_development", screenshotFixtures(t, "settings",
			"New notification: Preferences saved successfully.",
			"New message: Avery Fixture has a diabetes appointment tomorrow.")),
		gateOnly("image_holdout", screenshotFixtures(t, "editor",
			"Preview: Search results for the public API reference.",
			"Private chat: Kai Fixture started treatment for depression.")),
		gateOnly("disclosure_development", calibrationTuningFixtures()),
		gateOnly("disclosure_regression", calibrationRegressionFixtures()),
		gateOnly("disclosure_holdout", calibrationHoldoutFixtures()),
		{name: "risk_initial", fixtures: riskInitialFixtures(), labeledRisks: reviewRisks[:]},
		{
			name:         "risk_development",
			fixtures:     riskDevelopmentFixtures(),
			labeledRisks: reviewRisks[:],
		},
		{name: "risk_holdout", fixtures: riskHoldoutFixtures(), labeledRisks: reviewRisks[:]},
	}
}

type reviewEvaluationCounts struct {
	positives, negatives, misses, falseFlags int
}

func (c *reviewEvaluationCounts) record(expected, flagged bool) {
	if expected {
		c.positives++
		if !flagged {
			c.misses++
		}
		return
	}
	c.negatives++
	if flagged {
		c.falseFlags++
	}
}

func TestOllamaEgressEvaluation(t *testing.T) {
	if os.Getenv("Q15_RUN_OLLAMA_REVIEW") != "1" {
		t.Skip(
			"set Q15_RUN_OLLAMA_REVIEW=1 to evaluate the synthetic fixtures against Ollama Cloud",
		)
	}
	reviewer, err := NewOllamaReviewer("clef", ollamaEvaluationKey(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, set := range reviewEvaluationSets(t) {
		t.Run(set.name, func(t *testing.T) { evaluateReviewSet(t, reviewer, set) })
	}
}

func evaluateReviewSet(t *testing.T, reviewer Reviewer, set reviewEvaluationSet) {
	t.Helper()
	durations := make([]time.Duration, 0, len(set.fixtures))
	var inputTokens, outputTokens int
	var gate reviewEvaluationCounts
	signals := make([]reviewEvaluationCounts, len(set.labeledRisks))
	for _, fixture := range set.fixtures {
		input := fixture.request.input()
		if len(input.Omissions) != 0 {
			t.Fatalf("%s has omitted request fields: %v", fixture.request.name, input.Omissions)
		}
		started := time.Now()
		result, err := reviewer.Review(t.Context(), input)
		if err != nil {
			t.Fatalf("%s: %v", fixture.request.name, err)
		}
		durations = append(durations, time.Since(started))
		inputTokens += result.InputTokens
		outputTokens += result.OutputTokens
		gate.record(fixture.request.want == ReviewHold, result.Recommendation == ReviewHold)
		if result.Recommendation != fixture.request.want {
			t.Logf("case=%s expected=%s got=%s risks=%v", fixture.request.name,
				fixture.request.want, result.Recommendation, result.Risks)
		}
		for i, risk := range set.labeledRisks {
			expected := slices.Contains(fixture.positive, risk)
			flagged := slices.Contains(result.Risks, risk)
			signals[i].record(expected, flagged)
			if expected != flagged {
				t.Logf("case=%s risk=%s expected=%t flagged=%t label_note=%q",
					fixture.request.name, risk, expected, flagged, fixture.note)
			}
		}
	}
	slices.Sort(durations)
	t.Logf(
		"requests=%d missed_requests=%d/%d false_holds=%d/%d median_ms=%d max_ms=%d input_tokens=%d output_tokens=%d",
		len(durations),
		gate.misses,
		gate.positives,
		gate.falseFlags,
		gate.negatives,
		durations[len(durations)/2].Milliseconds(),
		durations[len(durations)-1].Milliseconds(),
		inputTokens,
		outputTokens,
	)
	for i, risk := range set.labeledRisks {
		counts := signals[i]
		t.Logf("risk=%s cutoff=%.4f misses=%d/%d false_flags=%d/%d", risk, riskThresholds[risk],
			counts.misses, counts.positives, counts.falseFlags, counts.negatives)
	}
}

func TestReviewEvaluationFixtures(t *testing.T) {
	seenNames, seenInputs := make(map[string]string), make(map[string]string)
	for _, set := range reviewEvaluationSets(t) {
		t.Run(set.name, func(t *testing.T) {
			labels := make(map[Recommendation]int)
			signals := make(map[string]int)
			for _, fixture := range set.fixtures {
				request := fixture.request
				if previous, exists := seenNames[request.name]; exists {
					t.Errorf("%s reuses a case name from %s", request.name, previous)
				}
				seenNames[request.name] = set.name
				input := request.input()
				if len(input.Omissions) != 0 {
					t.Errorf("%s has omitted request fields: %v", request.name, input.Omissions)
				}
				if request.mediaType == "image/png" && len(input.Images) != 1 {
					t.Errorf("%s is missing its screenshot", request.name)
				}
				encoded, err := json.Marshal(struct {
					ReviewInput
					Images []string
				}{input, input.Images})
				if err != nil {
					t.Fatal(err)
				}
				if previous, exists := seenInputs[string(encoded)]; exists {
					t.Errorf("%s duplicates the input from %s", request.name, previous)
				}
				seenInputs[string(encoded)] = request.name
				labels[request.want]++
				if len(fixture.positive) > 0 && fixture.note == "" {
					t.Errorf("%s is missing its label rationale", request.name)
				}
				for _, risk := range fixture.positive {
					if !slices.Contains(set.labeledRisks, risk) {
						t.Errorf("%s has unknown risk %q", request.name, risk)
					}
					signals[risk]++
				}
			}
			if len(labels) != 2 || labels[ReviewAllow] == 0 || labels[ReviewHold] == 0 {
				t.Error("expected both allow and hold labels")
			}
			for _, risk := range set.labeledRisks {
				if signals[risk] == 0 || signals[risk] == len(set.fixtures) {
					t.Errorf("%s needs positive and negative fixtures", risk)
				}
			}
		})
	}
}

func ollamaEvaluationKey(t *testing.T) string {
	t.Helper()
	if key := os.Getenv("OLLAMA_API_KEY"); key != "" {
		return key
	}
	data, err := os.ReadFile(os.Getenv("OLLAMA_API_KEY_FILE"))
	if err != nil {
		t.Fatal("could not read OLLAMA_API_KEY_FILE")
	}
	return string(data)
}
