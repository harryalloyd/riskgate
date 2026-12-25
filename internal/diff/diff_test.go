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
