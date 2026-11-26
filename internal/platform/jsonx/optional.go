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
