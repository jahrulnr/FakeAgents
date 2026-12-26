// Package mcpserver serves FakeAgents to AI agents as an MCP server on stdio:
// start and stop simulators in this process, and read back what they received.
package mcpserver

// Tool names and descriptions are read by a model. skills/fakeagents/SKILL.md
// describes the same tools; change both together.
const (
	serverName = "fakeagents"

	startDescription = "Start a fake OpenAI, Anthropic, and OpenRouter server on this computer and return its base URLs. " +
		"It answers deterministically and never calls a real model. " +
		"The instance stops when this MCP server stops. " +
		"Read the fakeagents skill for scenarios and config files."
	stopDescription = "Stop an instance that start created. " +
		"It cannot stop a server that something else started."
	listDescription    = "List the instances that start created and that are still running."
	inspectDescription = "Read one view of a running instance. " +
		"requests: what the app under test sent and which scenario answered, newest traffic included. " +
		"scenarios: every scenario name and trigger. " +
		"sessions: turn counters. active: requests still in flight. " +
		"config: the resolved configuration without secrets. dialects: provider-specific routes."
	resetDescription = "Clear the sessions, stored responses, rate limits, recorded requests, and sequence positions of an instance. " +
		"Use it between test cases."
	validateDescription = "Check a FakeAgents config file without starting it. Returns the scenario names, or the reason it is invalid."
)

type startInput struct {
	Config   string `json:"config,omitempty" jsonschema:"absolute path of a JSON or YAML config file, merged over the defaults"`
	Port     int    `json:"port,omitempty" jsonschema:"port to listen on; leave out for a free port, even when the config names one"`
	Scenario string `json:"scenario,omitempty" jsonschema:"scenario that answers every request that does not name another one"`
	Latency  bool   `json:"latency,omitempty" jsonschema:"keep the simulated latency; off by default so tests run fast"`
}

type startOutput struct {
	URL               string   `json:"url"`
	OpenAIBaseURL     string   `json:"openai_base_url"`
	AnthropicBaseURL  string   `json:"anthropic_base_url"`
	OpenRouterBaseURL string   `json:"openrouter_base_url"`
	Log               string   `json:"log"`
	Scenarios         []string `json:"scenarios"`
}

type instanceInput struct {
	URL string `json:"url,omitempty" jsonschema:"url of the instance; may be left out when exactly one instance is running"`
}

type stopOutput struct {
	Stopped string `json:"stopped"`
}

type listInput struct{}

type instanceView struct {
	URL    string `json:"url"`
	Config string `json:"config,omitempty"`
	Log    string `json:"log"`
}

type listOutput struct {
	Instances []instanceView `json:"instances"`
}

type inspectInput struct {
	URL   string `json:"url,omitempty" jsonschema:"url of any running FakeAgents server; may be left out when start created exactly one"`
	What  string `json:"what" jsonschema:"one of: requests, scenarios, sessions, active, config, dialects"`
	Limit int    `json:"limit,omitempty" jsonschema:"for requests only: how many of the most recent to return (default 20)"`
}

type resetInput struct {
	URL string `json:"url,omitempty" jsonschema:"url of any running FakeAgents server; may be left out when start created exactly one"`
}

type validateInput struct {
	Config string `json:"config" jsonschema:"absolute path of the config file"`
}

type validateOutput struct {
	Scenarios []string `json:"scenarios"`
}
