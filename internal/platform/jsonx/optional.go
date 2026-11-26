// Package jsonx holds small JSON helpers shared by request bodies.
package jsonx

import "encoding/json"

// OptionalString tells an absent key from an explicit null in a request body:
// Set is true when the key was present, and Value is nil for JSON null.
// A zero OptionalString means "key absent, leave unchanged".
type OptionalString struct {
	Set   bool
	Value *string
}

// UnmarshalJSON implements json.Unmarshaler. It is only called when the key is
// present in the object.
func (o *OptionalString) UnmarshalJSON(b []byte) error {
	o.Set = true
	if string(b) == "null" {
		o.Value = nil
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	o.Value = &s
	return nil
}

// MarshalJSON writes the value, or null when there is none, so a response can
// carry the stored value of an optional setting and a client that PUTs the
// whole object back sends the same thing it read.
func (o OptionalString) MarshalJSON() ([]byte, error) {
	if o.Value == nil {
		return []byte("null"), nil
	}
	return json.Marshal(*o.Value)
}
