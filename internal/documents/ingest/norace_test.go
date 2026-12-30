// Whether the tests run with the race detector: they do not in this file.

//go:build !race

package ingest_test

// racing is true with the race detector, which makes reading a large file ten times slower.
const racing = false
