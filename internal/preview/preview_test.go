package preview

import "testing"

func TestValidate(t *testing.T) {
	tests := []struct {
		command string
		args    map[string]any
		valid   bool
	}{
		{"snapshot", nil, true}, {"tap", map[string]any{"ref": "e123"}, true},
		{"tap", map[string]any{"ref": "e123456"}, false}, {"input", map[string]any{"ref": "e1", "text": "hello"}, true},
		{"scroll", map[string]any{"ref": "e1", "direction": "diagonal"}, false},
		{"eval", map[string]any{"code": "1+1"}, true}, {"unknown", nil, false},
	}
	for _, tt := range tests {
		if got := validate(tt.command, tt.args) == nil; got != tt.valid {
			t.Errorf("validate(%q, %v) = %v", tt.command, tt.args, got)
		}
	}
}
