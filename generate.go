//go:generate scripts/generate-buildconfig
//go:generate go run pkg/codegen/generator/cleanup/main.go
//go:generate go run pkg/codegen/main.go
//go:generate go run ./pkg/codegen/webhookconfig
//go:generate scripts/build-crds
package main
