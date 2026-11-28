package embedded

import "testing"

// TestLoadedLibraryPathRecordsWhatWasLoaded pins the contract the SurrealDB
// loader relies on to reuse the copy this package loaded instead of mapping a
// second one: a recorded name returns its path, an unknown one reports false.
func TestLoadedLibraryPathRecordsWhatWasLoaded(t *testing.T) {
	const name = "libexample_test_only.so"
	if _, ok := LoadedLibraryPath(name); ok {
		t.Fatalf("%s reported as loaded before anything recorded it", name)
	}
	loadedPaths.Store(name, "/tmp/extracted/"+name)
	t.Cleanup(func() { loadedPaths.Delete(name) })

	got, ok := LoadedLibraryPath(name)
	if !ok || got != "/tmp/extracted/"+name {
		t.Fatalf("LoadedLibraryPath(%q) = %q, %v; want the recorded path", name, got, ok)
	}
}
