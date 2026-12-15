package golang

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAssumedPackageName(t *testing.T) {
	tests := map[string]string{
		"time":                        "time",
		"example.com/m/store":         "store",
		"k8s.io/klog/v2":              "klog",
		"github.com/go-chi/chi/v5":    "chi",
		"gopkg.in/ini.v1":             "ini",
		"github.com/mattn/go-sqlite3": "sqlite3",
		"github.com/x/go-":            "go-",
		"v2":                          "v2",
		"example.com/m/v":             "v",
	}
	for importPath, want := range tests {
		assert.Equal(t, want, AssumedPackageName(importPath), importPath)
	}
}
