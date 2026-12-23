module github.com/mschulkind-oss/tillr-gate

go 1.26.0

require github.com/mschulkind-oss/tillr v0.0.0

require (
	github.com/klauspost/compress v1.18.0 // indirect
	github.com/pelletier/go-toml/v2 v2.4.3
	golang.org/x/sys v0.51.0
)

replace github.com/mschulkind-oss/tillr => ../tillr
