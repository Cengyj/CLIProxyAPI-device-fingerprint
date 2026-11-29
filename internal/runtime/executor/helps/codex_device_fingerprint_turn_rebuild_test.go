package helps

import (
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func TestCodexDeviceFingerprintTurnMetadataRebuild(t *testing.T) {
	deviceID := "11111111-2222-4333-8444-555555555555"

	tests := []struct {
		name          string
		input         string
		injectMissing bool
		wantKeep      bool
		wantContains  string
	}{
		{
			name:          "invalid_json_inject_false",
			input:         "not-json",
			injectMissing: false,
			wantKeep:      false,
			wantContains:  "",
		},
		{
			name:          "invalid_json_inject_true",
			input:         "not-json",
			injectMissing: true,
			wantKeep:      true,
			wantContains:  `"installation_id":"` + deviceID + `"`,
		},
		{
			name:          "null_inject_false",
			input:         "null",
			injectMissing: false,
			wantKeep:      false,
			wantContains:  "",
		},
		{
			name:          "null_inject_true",
			input:         "null",
			injectMissing: true,
			wantKeep:      true,
			wantContains:  `"installation_id":"` + deviceID + `"`,
		},
		{
			name:          "array_inject_false",
			input:         `["a","b"]`,
			injectMissing: false,
			wantKeep:      false,
			wantContains:  "",
		},
		{
			name:          "array_inject_true",
			input:         `["a","b"]`,
			injectMissing: true,
			wantKeep:      true,
			wantContains:  `"installation_id":"` + deviceID + `"`,
		},
		{
			name:          "string_inject_false",
			input:         `"just-a-string"`,
			injectMissing: false,
			wantKeep:      false,
			wantContains:  "",
		},
		{
			name:          "string_inject_true",
			input:         `"just-a-string"`,
			injectMissing: true,
			wantKeep:      true,
			wantContains:  `"installation_id":"` + deviceID + `"`,
		},
		{
			name:          "empty_object_inject_true",
			input:         `{}`,
			injectMissing: true,
			wantKeep:      true,
			wantContains:  `"installation_id":"` + deviceID + `"`,
		},
		{
			name:          "valid_with_other_fields_inject_true",
			input:         `{"sandbox":"browser","thread_source":"user"}`,
			injectMissing: true,
			wantKeep:      true,
			wantContains:  `"installation_id":"` + deviceID + `"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rewritten, keep := codexDeviceRewriteTurnWith(tt.input, deviceID, tt.injectMissing)
			
			if keep != tt.wantKeep {
				t.Errorf("keep = %v, want %v", keep, tt.wantKeep)
			}
			
			if !tt.wantKeep {
				if rewritten != "" {
					t.Errorf("expected empty rewritten when keep=false, got %q", rewritten)
				}
				return
			}
			
			// Verify output is valid JSON
			if !ojson.Valid(rewritten) {
				t.Errorf("rewritten is not valid JSON: %q", rewritten)
				return
			}
			
			// Verify output is an object
			root := ojson.Parse(rewritten)
			if !root.IsObject() {
				t.Errorf("rewritten is not a JSON object: %q", rewritten)
				return
			}
			
			// Verify contains expected content
			if tt.wantContains != "" {
				installID := root.Get("installation_id")
				if installID.Type != ojson.String || installID.Str != deviceID {
					t.Errorf("installation_id = %q (type %v), want %q", installID.Str, installID.Type, deviceID)
				}
			}
			
			// Verify other fields are preserved when input is valid object
			if tt.name == "valid_with_other_fields_inject_true" {
				sandbox := root.Get("sandbox")
				if sandbox.Type != ojson.String || sandbox.Str != "browser" {
					t.Errorf("sandbox field not preserved correctly")
				}
				threadSource := root.Get("thread_source")
				if threadSource.Type != ojson.String || threadSource.Str != "user" {
					t.Errorf("thread_source field not preserved correctly")
				}
			}
		})
	}
}

func TestCodexDeviceBuildMinimalTurnMetadata(t *testing.T) {
	deviceID := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	result := codexDeviceBuildMinimalTurnMetadata(deviceID)
	
	if !ojson.Valid(result) {
		t.Fatalf("result is not valid JSON: %q", result)
	}
	
	root := ojson.Parse(result)
	if !root.IsObject() {
		t.Fatalf("result is not a JSON object: %q", result)
	}
	
	installID := root.Get("installation_id")
	if installID.Type != ojson.String {
		t.Errorf("installation_id type = %v, want String", installID.Type)
	}
	if installID.Str != deviceID {
		t.Errorf("installation_id = %q, want %q", installID.Str, deviceID)
	}
	
	// Verify no extra fields
	count := 0
	root.ForEach(func(key, value ojson.Result) bool {
		count++
		return true
	})
	if count != 1 {
		t.Errorf("minimal metadata has %d fields, want 1", count)
	}
}
