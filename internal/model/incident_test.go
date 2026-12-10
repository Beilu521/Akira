package model

import "testing"

func TestNormalizeSymptom(t *testing.T) {
	a := NormalizeSymptom("write /data/cache/seg-77.bin: no space left (req_id=88213)")
	b := NormalizeSymptom("write /data/cache/seg-78.bin: no space left (req_id=90001)")
	if a != b {
		t.Fatalf("dynamic ids must collapse: %q != %q", a, b)
	}
	if NormalizeSymptom("  Multiple   spaces\tHERE ") != "multiple spaces here" {
		t.Fatalf("whitespace/case normalization broken: %q", NormalizeSymptom("  Multiple   spaces\tHERE "))
	}
}

func TestIncidentFingerprintStable(t *testing.T) {
	f1 := IncidentFingerprint("src-a", "disk_full", "no space left on device (attempt 12)")
	f2 := IncidentFingerprint("src-a", "disk_full", "no space left on device (attempt 99)")
	if f1 != f2 {
		t.Fatal("same source/rule/symptom must share fingerprint")
	}
	if f1 == IncidentFingerprint("src-b", "disk_full", "no space left on device") {
		t.Fatal("different source must not share fingerprint")
	}
	if f1 == IncidentFingerprint("src-a", "oom", "no space left on device") {
		t.Fatal("different rule must not share fingerprint")
	}
	if len(f1) != 32 {
		t.Fatalf("fingerprint length = %d, want 32", len(f1))
	}
}

func TestMapSeverity(t *testing.T) {
	for in, want := range map[string]string{
		"P0": "P0", "p1": "P1", "P2": "P2", " p3 ": "P3",
		"critical": "P1", "fatal": "P1", "error": "P1", "warning": "P2", "warn": "P2",
		"": "P3", "P9": "P3", "unknown": "P3", "info": "P3",
	} {
		if got := MapSeverity(in); got != want {
			t.Errorf("MapSeverity(%q) = %q, want %q", in, got, want)
		}
	}
}
