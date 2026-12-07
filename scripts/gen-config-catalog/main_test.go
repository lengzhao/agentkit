package main

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestFormatTypeKeepsRawMessageStableAcrossGoVersions(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  string
	}{
		{json.RawMessage{}, "json.RawMessage"},
		{map[string]json.RawMessage{}, "map[string]json.RawMessage"},
		{[]json.RawMessage{}, "[]json.RawMessage"},
		{(*json.RawMessage)(nil), "*json.RawMessage"},
		{[2]json.RawMessage{}, "[2]json.RawMessage"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			if got := formatType(reflect.TypeOf(tc.value)); got != tc.want {
				t.Fatalf("formatType = %q, want %q", got, tc.want)
			}
		})
	}
}
