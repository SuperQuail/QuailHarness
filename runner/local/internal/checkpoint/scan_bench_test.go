package checkpoint

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Measure a cold launch and repeat observation separately. Only Capture is
// timed, including object publication and the durable snapshot manifest.
func BenchmarkAutomaticSnapshot(b *testing.B) {
	root := b.TempDir()
	const files = 512
	for i := range files {
		dir := filepath.Join(root, "src", fmt.Sprintf("module-%02d", i/32), "lib")
		if err := os.MkdirAll(dir, 0700); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file-%03d", i)), []byte(fmt.Sprintf("%04096d", i)), 0600); err != nil {
			b.Fatal(err)
		}
	}
	for _, name := range []string{"cold", "repeat"} {
		b.Run(name, func(b *testing.B) {
			b.StopTimer()
			var store *Store
			var opts Options
			for range b.N {
				if store == nil || name == "cold" {
					var err error
					store, err = Open(b.TempDir())
					if err != nil {
						b.Fatal(err)
					}
					opts = Options{AutoLimit: MaxFileBytes, Cache: &Cache{}}
					if name == "repeat" {
						if _, err := store.Capture(b.Context(), root, opts); err != nil {
							b.Fatal(err)
						}
					}
				}
				b.StartTimer()
				_, err := store.Capture(b.Context(), root, opts)
				b.StopTimer()
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
