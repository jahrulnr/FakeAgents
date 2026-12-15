package httpapi_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/jahrulnr/fakeagents/internal/config"
	"github.com/jahrulnr/fakeagents/internal/scenario"
)

// decisionsBody returns a request exercising every question type.
func decisionsBody(model string) map[string]any {
	return map[string]any{
		"model": model,
		"state": map[string]any{"ticket": "checkout shows a blank page", "tier": "enterprise"},
		"questions": map[string]any{
			"is_bug": map[string]any{
				"type":         "noul",
				"instructions": "Is the customer reporting a defect?",
				"criteria": map[string]any{
					"true":  "Broken or unexpected product behaviour.",
					"false": "A question or feature request.",
				},
			},
			"team": map[string]any{
				"type":         "choice",
				"instructions": "Which team owns this?",
				"criteria": map[string]any{
					"payments": "Checkout, billing, or payments.",
					"frontend": "Rendering or browser issues.",
					"account":  "Login, permissions, or profile.",
				},
			},
			"urgency": map[string]any{
				"type":       "score",
				"criteria":   []any{"Can wait", "Fix this week", "Blocking revenue"},
				"instructed": nil,
			},
			"mug": map[string]any{
				"type":         "box",
				"instructions": "The coffee mug in img-1",
			},
		},
		"assets": map[string]any{
			"img-1": map[string]any{"type": "image", "format": "png", "data_base64": "iVBORw0KGgo="},
		},
	}
}

func TestOpenRouterDecisions(t *testing.T) {
	server := newServer(t, nil)
	res, body := server.post(t, "/api/alpha/decisions", decisionsBody("fake-decide"), nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, body)
	}
	payload := decodeMap(t, body)
	if payload["model"] != "fake-decide" || payload["provider"] != "FakeAgents" {
		t.Fatalf("identity = %v", payload)
	}
	answers := payload["answers"].(map[string]any)

	noul := answers["is_bug"].(map[string]any)
	if noul["type"] != "noul" || noul["noul"].(float64) <= 0 || noul["noul"].(float64) > 1 {
		t.Fatalf("noul answer = %v", noul)
	}
	choice := answers["team"].(map[string]any)
	if choice["type"] != "choice" || choice["choice"] != "account" {
		t.Fatalf("choice answer = %v", choice)
	}
	probabilities := choice["probabilities"].(map[string]any)
	total := 0.0
	for _, value := range probabilities {
		total += value.(float64)
	}
	if len(probabilities) != 3 || total < 0.999 || total > 1.001 || probabilities["account"].(float64) != 0.7 {
		t.Fatalf("choice probabilities = %v (sum %v)", probabilities, total)
	}
	score := answers["urgency"].(map[string]any)
	if score["type"] != "score" || score["score"] != float64(1) || score["legend"].(map[string]any)["2"] != "Blocking revenue" {
		t.Fatalf("score answer = %v", score)
	}
	box := answers["mug"].(map[string]any)
	corners := box["box"].(map[string]any)
	if box["type"] != "box" || corners["top"].(float64) >= corners["bottom"].(float64) || corners["left"].(float64) >= corners["right"].(float64) {
		t.Fatalf("box answer = %v", box)
	}
	usage := payload["usage"].(map[string]any)
	if usage["input_tokens"].(float64) <= 0 || usage["output_tokens"].(float64) <= 0 {
		t.Fatalf("usage = %v", usage)
	}
}

func TestOpenRouterSystemOneSharesTheContract(t *testing.T) {
	server := newServer(t, nil)
	res, body := server.post(t, "/api/v1/systemone", decisionsBody("fake-decide"), nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("systemone status = %d: %s", res.StatusCode, body)
	}
	systemOne := decodeMap(t, body)
	res, body = server.post(t, "/api/alpha/decisions", decisionsBody("fake-decide"), nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("decisions status = %d: %s", res.StatusCode, body)
	}
	decisions := decodeMap(t, body)
	if !slices.Equal(mapKeys(systemOne["answers"]), mapKeys(decisions["answers"])) {
		t.Fatalf("answers differ: %v vs %v", systemOne["answers"], decisions["answers"])
	}
}

func TestOpenRouterDecisionsScenarioOverrides(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Scenarios = append(cfg.Scenarios, scenario.Spec{
			Name:  "forced-decision",
			Match: scenario.Match{Triggers: []string{"forced-decision"}},
			Respond: scenario.Respond{Decision: &scenario.DecisionSpec{
				Answers: map[string]scenario.DecisionAnswer{
					"team": {
						Choice:        new("payments"),
						Probabilities: map[string]float64{"payments": 0.97, "frontend": 0.02, "account": 0.01},
						Confidence:    new(0.97),
					},
					"is_bug": {Noul: new(0.11), Confidence: new(0.6)},
					"urgency": {Score: new(2.0),
						Probabilities: map[string]float64{"0": 0, "1": 0.05, "2": 0.95}},
				},
				Refuse: []string{"mug"},
			}},
		})
	})
	res, body := server.post(t, "/api/alpha/decisions", decisionsBody("fake-decide"), map[string]string{"X-FakeAgents-Scenario": "forced-decision"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, body)
	}
	answers := decodeMap(t, body)["answers"].(map[string]any)
	team := answers["team"].(map[string]any)
	if team["choice"] != "payments" || team["confidence"].(float64) != 0.97 ||
		team["probabilities"].(map[string]any)["payments"].(float64) != 0.97 {
		t.Fatalf("overridden choice = %v", team)
	}
	if answers["is_bug"].(map[string]any)["noul"].(float64) != 0.11 {
		t.Fatalf("overridden noul = %v", answers["is_bug"])
	}
	urgency := answers["urgency"].(map[string]any)
	if urgency["score"].(float64) != 2 || urgency["probabilities"].(map[string]any)["2"].(float64) != 0.95 {
		t.Fatalf("overridden score = %v", urgency)
	}
	if mug := answers["mug"].(map[string]any); mug["type"] != "refusal" || len(mug) != 1 {
		t.Fatalf("refused question = %v", mug)
	}
}

func TestOpenRouterDecisionsValidation(t *testing.T) {
	server := newServer(t, nil)
	for name, body := range map[string]map[string]any{
		"missing state": {
			"model":     "fake-decide",
			"questions": map[string]any{"q": map[string]any{"type": "noul"}},
		},
		"empty questions": {
			"model": "fake-decide",
			"state": "hello",
		},
		"unknown type": {
			"model":     "fake-decide",
			"state":     "hello",
			"questions": map[string]any{"q": map[string]any{"type": "likert"}},
		},
		"choice without criteria": {
			"model":     "fake-decide",
			"state":     "hello",
			"questions": map[string]any{"q": map[string]any{"type": "choice"}},
		},
		"score with empty criteria": {
			"model":     "fake-decide",
			"state":     "hello",
			"questions": map[string]any{"q": map[string]any{"type": "score", "criteria": []any{}}},
		},
		"box without instructions": {
			"model":     "fake-decide",
			"state":     "hello",
			"questions": map[string]any{"q": map[string]any{"type": "box"}},
		},
		"malformed asset": {
			"model":     "fake-decide",
			"state":     "img-1",
			"questions": map[string]any{"q": map[string]any{"type": "noul"}},
			"assets":    map[string]any{"img-1": map[string]any{"type": "image", "format": "gif", "data_base64": "aGk="}},
		},
		"unused asset": {
			"model":     "fake-decide",
			"state":     "hello",
			"questions": map[string]any{"q": map[string]any{"type": "noul"}},
			"assets":    map[string]any{"img-9": map[string]any{"type": "image", "format": "png", "data_base64": "iVBORw0KGgo="}},
		},
	} {
		res, payload := server.post(t, "/api/alpha/decisions", body, nil)
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 400: %s", name, res.StatusCode, payload)
		}
		if openRouterErrorType(t, decodeMap(t, payload)) != "invalid_request" {
			t.Fatalf("%s error = %s", name, payload)
		}
	}
}

func TestOpenRouterDecisionsTypeSafeIDs(t *testing.T) {
	server := newServer(t, nil)
	body := decisionsBody("jev-1.13")
	res, payload := server.post(t, "/api/v1/systemone", body, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, payload)
	}
	if model := decodeMap(t, payload)["model"]; model != "typesafe/jev-1.13" {
		t.Fatalf("mapped model = %v", model)
	}
	body["model"] = "jev-latest"
	res, payload = server.post(t, "/api/v1/systemone", body, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("latest status = %d: %s", res.StatusCode, payload)
	}
	if model := decodeMap(t, payload)["model"]; model != "typesafe/jev-1.13" {
		t.Fatalf("jev-latest mapped to %v", model)
	}

	strict := newServer(t, func(cfg *config.Config) { cfg.Defaults.StrictModels = true })
	res, payload = strict.post(t, "/api/v1/systemone", decisionsBody("jev-1.13"), nil)
	if res.StatusCode != http.StatusNotFound || openRouterErrorType(t, decodeMap(t, payload)) != "not_found" {
		t.Fatalf("strict typesafe status = %d: %s", res.StatusCode, payload)
	}
}

func TestOpenRouterDecisionsObservability(t *testing.T) {
	server := newServer(t, nil)
	if res, body := server.post(t, "/api/alpha/decisions", decisionsBody("fake-decide"), nil); res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, body)
	}
	record := lastRequest(t, server)
	if record["endpoint"] != "decisions" || record["model"] != "fake-decide" || record["status"] != float64(200) {
		t.Fatalf("recorded request = %v", record)
	}
}

func extractionBody() map[string]any {
	return map[string]any{
		"model":          "fake-extract",
		"state":          "Invoice INV-2291 issued 2026-09-02, net 30. Contacts: Dana Ruiz, Priya Shah. Total $1080.",
		"reference_date": "2026-10-28",
		"fields": map[string]any{
			"invoice_number": map[string]any{"type": "text"},
			"total":          map[string]any{"type": "number", "unit": "USD", "decimals": 2},
			"due_date":       map[string]any{"type": "date"},
			"contacts":       map[string]any{"type": "list", "items": "text"},
			"days_to_pay":    map[string]any{"type": "estimate", "min": 0, "max": 120},
			"eta":            map[string]any{"type": "forecast", "min": 1, "max": 9, "horizon": 3, "interval": "day"},
			"term":           map[string]any{"type": "duration", "unit": "days"},
			"cutoff":         map[string]any{"type": "time"},
			"stamp":          map[string]any{"type": "datetime"},
		},
	}
}

func TestOpenRouterExtractions(t *testing.T) {
	server := newServer(t, nil)
	res, body := server.post(t, "/api/alpha/extractions", extractionBody(), nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, body)
	}
	payload := decodeMap(t, body)
	answers := payload["answers"].(map[string]any)
	if len(answers) != 9 {
		t.Fatalf("answers = %v", answers)
	}
	if answer := answers["invoice_number"].(map[string]any); answer["type"] != "text" || answer["value"] != "simulated" {
		t.Fatalf("text answer = %v", answer)
	}
	if answer := answers["total"].(map[string]any); answer["type"] != "number" || answer["value"].(float64) != 42.5 || answer["unit"] != "USD" {
		t.Fatalf("number answer = %v", answer)
	}
	if answer := answers["due_date"].(map[string]any); answer["value"] != "2026-10-28" {
		t.Fatalf("date answer = %v", answer)
	}
	contacts := answers["contacts"].(map[string]any)
	if len(contacts["value"].([]any)) != 2 || len(contacts["confidences"].([]any)) != 2 {
		t.Fatalf("list answer = %v", contacts)
	}
	estimate := answers["days_to_pay"].(map[string]any)
	if estimate["value"].(float64) != 60 || estimate["p10"].(float64) != 30 || estimate["p90"].(float64) != 90 {
		t.Fatalf("estimate answer = %v", estimate)
	}
	forecast := answers["eta"].(map[string]any)
	if len(forecast["value"].([]any)) != 3 || len(forecast["steps"].([]any)) != 3 {
		t.Fatalf("forecast answer = %v", forecast)
	}
	if answer := answers["term"].(map[string]any); answer["unit"] != "days" {
		t.Fatalf("duration answer = %v", answer)
	}
}

func TestOpenRouterExtractionsValidation(t *testing.T) {
	server := newServer(t, nil)
	base := func() map[string]any { return extractionBody() }
	cases := map[string]func(map[string]any){
		"missing state":  func(body map[string]any) { delete(body, "state") },
		"missing fields": func(body map[string]any) { delete(body, "fields") },
		"unknown field type": func(body map[string]any) {
			body["fields"].(map[string]any)["total"].(map[string]any)["type"] = "currency"
		},
		"list without items": func(body map[string]any) {
			delete(body["fields"].(map[string]any)["contacts"].(map[string]any), "items")
		},
		"estimate without max": func(body map[string]any) {
			delete(body["fields"].(map[string]any)["days_to_pay"].(map[string]any), "max")
		},
		"forecast horizon":   func(body map[string]any) { body["fields"].(map[string]any)["eta"].(map[string]any)["horizon"] = 0 },
		"bad reference date": func(body map[string]any) { body["reference_date"] = "28-10-2026" },
		"unknown field key":  func(body map[string]any) { body["fields"].(map[string]any)["total"].(map[string]any)["decimals"] = 9 },
		"unknown top key":    func(body map[string]any) { body["questions"] = map[string]any{} },
	}
	for name, mutate := range cases {
		body := base()
		mutate(body)
		res, payload := server.post(t, "/api/alpha/extractions", body, nil)
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 400: %s", name, res.StatusCode, payload)
		}
	}
}

func TestOpenRouterExtractionsScenarioOverride(t *testing.T) {
	server := newServer(t, func(cfg *config.Config) {
		cfg.Scenarios = append(cfg.Scenarios, scenario.Spec{
			Name:  "forced-extraction",
			Match: scenario.Match{Triggers: []string{"forced-extraction"}},
			Respond: scenario.Respond{Extraction: &scenario.ExtractionSpec{
				Fields: map[string]scenario.ExtractionAnswer{
					"total":          {Value: 1080.5, Confidence: new(0.99), PNull: new(0.001), Span: []int{70, 76}},
					"contacts":       {Value: []any{"Dana Ruiz"}},
					"invoice_number": {Value: "INV-2291"},
				},
			}},
		})
	})
	res, body := server.post(t, "/api/alpha/extractions", extractionBody(), map[string]string{"X-FakeAgents-Scenario": "forced-extraction"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, body)
	}
	answers := decodeMap(t, body)["answers"].(map[string]any)
	total := answers["total"].(map[string]any)
	if total["value"].(float64) != 1080.5 || total["confidence"].(float64) != 0.99 || total["p_null"].(float64) != 0.001 {
		t.Fatalf("overridden number = %v", total)
	}
	if span := total["span"].([]any); len(span) != 2 || span[0].(float64) != 70 {
		t.Fatalf("overridden span = %v", total["span"])
	}
	if contacts := answers["contacts"].(map[string]any); len(contacts["value"].([]any)) != 1 {
		t.Fatalf("overridden list = %v", contacts)
	}
	if invoice := answers["invoice_number"].(map[string]any); invoice["value"] != "INV-2291" {
		t.Fatalf("overridden text = %v", invoice)
	}
}

func TestOpenRouterExtractionsObservability(t *testing.T) {
	server := newServer(t, nil)
	if res, body := server.post(t, "/api/alpha/extractions", extractionBody(), nil); res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", res.StatusCode, body)
	}
	record := lastRequest(t, server)
	if record["endpoint"] != "extractions" || record["model"] != "fake-extract" {
		t.Fatalf("recorded request = %v", record)
	}
}

func mapKeys(value any) []string {
	object, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func lastRequest(t *testing.T, server *testServer) map[string]any {
	t.Helper()
	res, body := server.get(t, "/_fakeagents/requests?limit=1", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("requests status = %d: %s", res.StatusCode, body)
	}
	data := decodeMap(t, body)["data"].([]any)
	if len(data) == 0 {
		t.Fatalf("no recorded requests")
	}
	return data[0].(map[string]any)
}
