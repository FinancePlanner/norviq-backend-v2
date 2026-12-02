package ai

import (
	"context"
	"encoding/json"
	"testing"
)

// nestedTool is an array-of-objects parameter with maxItems, as build_chart
// declares its panels.
func nestedTool() Tool {
	four := 4
	return NewTool("build_chart", "Chart.", JSONSchema{
		Properties: map[string]Parameter{
			"panels": {
				Type:     "array",
				MaxItems: &four,
				Items: JSONSchema{
					Properties: map[string]Parameter{
						"kind":    {Type: "string", EnumValues: []string{"line", "area", "bar"}},
						"symbols": {Type: "array", MaxItems: &four, Items: Parameter{Type: "string"}},
					},
					Required: []string{"kind", "symbols"},
				},
			},
		},
		Required: []string{"panels"},
	})
}

// wantNested checks a decoded schema keeps the nested items object and both
// maxItems.
func wantNested(t *testing.T, schema map[string]any) {
	t.Helper()
	panels, _ := schema["properties"].(map[string]any)["panels"].(map[string]any)
	if panels["type"] != "array" || panels["maxItems"] != float64(4) {
		t.Fatalf("panels: %v", panels)
	}
	items, _ := panels["items"].(map[string]any)
	if items["type"] != "object" {
		t.Fatalf("items: %v", items)
	}
	props, _ := items["properties"].(map[string]any)
	kind, _ := props["kind"].(map[string]any)
	symbols, _ := props["symbols"].(map[string]any)
	if len(kind["enum"].([]any)) != 3 || symbols["maxItems"] != float64(4) {
		t.Fatalf("item properties: %v", props)
	}
	if symbols["items"].(map[string]any)["type"] != "string" {
		t.Fatalf("symbols items: %v", symbols)
	}
	if req, _ := items["required"].([]any); len(req) != 2 {
		t.Fatalf("items required: %v", items["required"])
	}
}

func TestAnthropicToolEncodingKeepsNestedItemsAndMaxItems(t *testing.T) {
	body := build([]Message{Text("user", "Chart it")}, []Tool{nestedTool()}, "", 4096, thinkingOn)
	var req struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"input_schema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(encoded(t, body)), &req); err != nil {
		t.Fatal(err)
	}
	eq(t, req.Tools[0].Name, "build_chart")
	wantNested(t, req.Tools[0].InputSchema)
}

func TestOpenAIToolEncodingKeepsNestedItemsAndMaxItems(t *testing.T) {
	stub := newStub(t, stubReply{200, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`})
	client := &OpenAIClient{APIKey: "k", Model: "m", BaseURL: stub.srv.URL, MaxTokens: 700, Logger: quiet}
	if _, err := client.Chat(context.Background(), []Message{Text("user", "Chart it")}, []Tool{nestedTool()}, ""); err != nil {
		t.Fatal(err)
	}
	var req struct {
		Tools []struct {
			Function struct {
				Parameters map[string]any `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(stub.requests()[0].body, &req); err != nil {
		t.Fatal(err)
	}
	wantNested(t, req.Tools[0].Function.Parameters)
}

// A parameter without maxItems encodes as before: no key.
func TestParameterOmitsMaxItemsWhenNil(t *testing.T) {
	b, err := json.Marshal(Parameter{Type: "string"})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, string(b), `{"type":"string"}`)
}
