module github.com/mschulkind-oss/tillr-repo-gate

go 1.26.0

replace github.com/mschulkind-oss/tillr => ../tillr

replace github.com/mschulkind-oss/tillr-gate => ../tillr-gate

require (
	github.com/mschulkind-oss/tillr v0.0.0
	github.com/mschulkind-oss/tillr-gate v0.0.0-00010101000000-000000000000
)

require github.com/pelletier/go-toml/v2 v2.4.3 // indirect
