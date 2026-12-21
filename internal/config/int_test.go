package config

import "testing"

func TestInt(t *testing.T) {
	cases := []struct {
		raw  string
		want int
	}{{"", 20}, {" 5 ", 5}, {"0", 0}, {"-1", 20}, {"ten", 20}, {"3.5", 20}}
	for _, c := range cases {
		if got := Int(c.raw, 20); got != c.want {
			t.Errorf("Int(%q) = %d, want %d", c.raw, got, c.want)
		}
	}
}
