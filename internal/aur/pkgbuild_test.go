package aur

import "testing"

func TestParallelBuild(t *testing.T) {
	if ParallelBuild("build() {\n  python -m build --wheel --no-isolation\n}\n") {
		t.Fatal("python build was treated as parallel")
	}
	if !ParallelBuild("build() {\n  cmake -B build\n  cmake --build build\n}\n") {
		t.Fatal("cmake was treated as serial")
	}
	if ParallelBuild("build() {\n  makepkg\n}\n") {
		t.Fatal("makepkg matched make")
	}
	if ParallelBuild("package() {\n  make install\n}\n") {
		t.Fatal("make outside build() counted")
	}
	if !ParallelBuild("build() {\n  cargo build --release\n}\n") {
		t.Fatal("cargo was treated as serial")
	}
	nested := "build() {\n  echo \"{ not a function\"\n  meson setup build\n}\n"
	if !ParallelBuild(nested) {
		t.Fatal("meson inside quotes-and-braces was missed")
	}
}
