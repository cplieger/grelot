package where

import "testing"

func TestMachineValue(t *testing.T) {
	// Expected values: printf '%s' <raw> | openssl dgst -sha256 -hmac 'grelot machine', cut to 32 hex.
	const dmi = "dmi:fc59f36df66249a0e8e6a447823ec7d1" // gitleaks:allow
	tests := []struct {
		name, kind, raw, want string
	}{
		{"dmi", kindDMI, "4c4c4544-0042-3510-8051-b4c04f334a32", dmi},
		{"upper case", kindDMI, "4C4C4544-0042-3510-8051-B4C04F334A32", dmi},
		{"trailing newline", kindDMI, "4c4c4544-0042-3510-8051-b4c04f334a32\n", dmi},
		{"all zero", kindDMI, "00000000-0000-0000-0000-000000000000", ""},
		{"all F", kindDMI, "FFFFFFFF-FFFF-FFFF-FFFF-FFFFFFFFFFFF", ""},
		{"placeholder", kindDMI, "03000200-0400-0500-0006-000700080009", ""},
		{"placeholder upper case", kindDMI, "5C4606FA-192F-453A-B299-7B088C63BB9B", ""},
		{"placeholder 3", kindDMI, "00020003-0004-0005-0006-000700080009", ""},
		{"placeholder 4", kindDMI, "31393138-3538-5a43-3135-353130323750", ""},
		{"placeholder 5", kindDMI, "00000000-0000-0000-0807-060504030201", ""},
		{"forty digits", kindDMI, "00000000-2093bfe3-e53b-4fc3-9cb1-9217ea6228c7", ""},
		{"non-hex character", kindDMI, "4c4c4544-0042-3510-8051-b4c04f334a3g", ""},
		{"empty", kindDMI, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := machineValue(tt.kind, tt.raw); got != tt.want {
				t.Errorf("machineValue(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestRemote(t *testing.T) {
	// printf '%s' <remote> | openssl dgst -sha256 -hmac 'grelot remote', cut to 32 hex.
	tests := []struct{ remote, want string }{
		{"github.com/cplieger/toolbelt", "3b9c6e0d9248a2015132854ae815633b"}, // gitleaks:allow
		{"gitlab.example.com/team/docs", "c5a54b6f1567ce7ff3e9f56d584b1498"}, // gitleaks:allow
	}
	for _, tt := range tests {
		if got := Remote(tt.remote); got != tt.want {
			t.Errorf("Remote(%q) = %q, want %q", tt.remote, got, tt.want)
		}
	}
}
