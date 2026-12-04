package proc

import "testing"

func TestExeNamed(t *testing.T) {
	m := ExeNamed("agy.exe")
	if !m(`C:\Users\x\AppData\Local\agy\bin\AGY.EXE`) || m(`C:\x\notagy.exe`) {
		t.Fatal("ExeNamed mismatch")
	}
}

func TestVersionOfMissingExeIsEmpty(t *testing.T) {
	if v := Version("definitely-not-a-real-binary-asb"); v != "" {
		t.Fatalf("got %q", v)
	}
}
