package httpapi

import (
	"reflect"
	"testing"
)

func TestOpenCodeMCPServerNames(t *testing.T) {
	tests := []struct {
		name, document string
		want           []string
	}{
		{"two servers, sorted, none of their values", `{"mcp":{"tracker":{"type":"remote","url":"https://s3cret.example.test","headers":{"Authorization":"Bearer s3cret"}},"docs":{"type":"local","command":["s3cret"]}}}`, []string{"docs", "tracker"}},
		{"no mcp key", `{"provider":{"anthropic":{"options":{"apiKey":"s3cret"}}}}`, []string{}},
		{"an empty mcp object", `{"mcp":{}}`, []string{}},
		{"mcp not an object", `{"mcp":["s3cret"]}`, []string{}},
		{"not JSON", `s3cret`, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := openCodeMCPServerNames([]byte(tt.document)); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("openCodeMCPServerNames(%s) = %#v, want %#v", tt.document, got, tt.want)
			}
		})
	}
}
