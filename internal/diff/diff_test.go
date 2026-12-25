package diff

import (
	"maps"
	"testing"
)

func TestAdded(t *testing.T) {
	patch := "@@ -1,3 +1,4 @@ func x\n a\n-b\n+B\n+B2\n c\n@@ -20 +21,2 @@\n z\n+end\n\\ No newline at end of file"
	want := map[int]string{2: "B", 3: "B2", 22: "end"}
	if got := Added(patch); !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestAddedEmptyPatch(t *testing.T) {
	if got := Added(""); len(got) != 0 {
		t.Errorf("got %v, want nothing", got)
	}
}

func TestReverse(t *testing.T) {
	patch := "@@ -1,3 +1,4 @@ func x\n a\n-b\n+B\n+B2\n c\n@@ -20 +21,2 @@\n z\n+end"
	want := "@@ -1,4 +1,3 @@ func x\n a\n-B\n-B2\n+b\n c\n@@ -21,2 +20 @@\n z\n-end"
	got := Reverse(patch)
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if back := Reverse(got); back != patch {
		t.Errorf("reversing twice should restore the patch, got:\n%s", back)
	}
	if lines := Added(got); !maps.Equal(lines, map[int]string{2: "b"}) {
		t.Errorf("added lines = %v, want the old line at its old number", lines)
	}
}
