package jsonx

import (
	"encoding/json"
	"testing"
)

func TestOptionalString(t *testing.T) {
	type body struct {
		X OptionalString `json:"x"`
	}
	var absent, null, value, bad body
	if err := json.Unmarshal([]byte(`{}`), &absent); err != nil || absent.X.Set || absent.X.Value != nil {
		t.Fatalf("absent: %+v %v", absent, err)
	}
	if err := json.Unmarshal([]byte(`{"x":null}`), &null); err != nil || !null.X.Set || null.X.Value != nil {
		t.Fatalf("null: %+v %v", null, err)
	}
	if err := json.Unmarshal([]byte(`{"x":"CHF"}`), &value); err != nil || !value.X.Set || value.X.Value == nil || *value.X.Value != "CHF" {
		t.Fatalf("value: %+v %v", value, err)
	}
	if err := json.Unmarshal([]byte(`{"x":5}`), &bad); err == nil {
		t.Fatal("a number must be rejected")
	}
}

func TestOptionalStringMarshal(t *testing.T) {
	v := "CHF"
	for in, want := range map[string]OptionalString{`null`: {}, `"CHF"`: {Set: true, Value: &v}} {
		b, err := json.Marshal(want)
		if err != nil || string(b) != in {
			t.Fatalf("%+v -> %s %v, want %s", want, b, err, in)
		}
	}
}
