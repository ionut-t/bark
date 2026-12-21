package manifest

import (
	"testing"

	"github.com/ionut-t/bark/v2/internal/enclosing/golang"
	"github.com/stretchr/testify/assert"
)

func TestGoModRequirement(t *testing.T) {
	const goMod0 = "module example.com/m\n\ngo 1.27.5\n\nrequire (\n\tgithub.com/go-logr/logr v1.4.1\n\tk8s.io/klog/v2 v2.120.1\n)\n"

	tests := []struct {
		name, goMod, imp string
		want             GoRequire
		ok               bool
	}{
		{name: "a required module", goMod: goMod0, imp: "k8s.io/klog/v2", want: GoRequire{"k8s.io/klog/v2", "k8s.io/klog/v2", "v2.120.1"}, ok: true},
		{name: "a package below it", goMod: "module m\n\nrequire github.com/stretchr/testify v1.11.1 // indirect\n", imp: "github.com/stretchr/testify/require", want: GoRequire{"github.com/stretchr/testify", "github.com/stretchr/testify", "v1.11.1"}, ok: true},
		{name: "the longest module path", goMod: "module m\n\nrequire (\n\tgithub.com/grafana/authlib v0.1.0\n\tgithub.com/grafana/authlib/types v0.2.0\n)\n", imp: "github.com/grafana/authlib/types", want: GoRequire{"github.com/grafana/authlib/types", "github.com/grafana/authlib/types", "v0.2.0"}, ok: true},
		{name: "a replace", goMod: goMod0 + "replace k8s.io/klog/v2 => github.com/fork/klog/v2 v2.0.0-fork\n", imp: "k8s.io/klog/v2", want: GoRequire{"k8s.io/klog/v2", "github.com/fork/klog/v2", "v2.0.0-fork"}, ok: true},
		{name: "a replace of one version", goMod: goMod0 + "replace (\n\tk8s.io/klog/v2 v2.120.1 => github.com/fork/klog/v2 v2.0.1\n)\n", imp: "k8s.io/klog/v2", want: GoRequire{"k8s.io/klog/v2", "github.com/fork/klog/v2", "v2.0.1"}, ok: true},
		{name: "a replace of another version", goMod: goMod0 + "replace k8s.io/klog/v2 v2.0.0 => github.com/fork/klog/v2 v2.0.1\n", imp: "k8s.io/klog/v2", want: GoRequire{"k8s.io/klog/v2", "k8s.io/klog/v2", "v2.120.1"}, ok: true},
		{name: "a quoted replace", goMod: goMod0 + "replace \"k8s.io/klog/v2\" => \"github.com/fork/klog/v2\" v2.0.0-fork\n", imp: "k8s.io/klog/v2", want: GoRequire{"k8s.io/klog/v2", "github.com/fork/klog/v2", "v2.0.0-fork"}, ok: true},
		{name: "a quoted local replace", goMod: goMod0 + "replace \"k8s.io/klog/v2\" => \"./klog\"\n", imp: "k8s.io/klog/v2"},
		{name: "an escaped local replace", goMod: goMod0 + "replace \"k8s.io/\\x6blog/v2\" => ./klog\n", imp: "k8s.io/klog/v2"},
		{name: "a raw-quoted require", goMod: "module m\n\nrequire `k8s.io/klog/v2` v2.120.1\n", imp: "k8s.io/klog/v2", want: GoRequire{"k8s.io/klog/v2", "k8s.io/klog/v2", "v2.120.1"}, ok: true},
		{name: "a local replace", goMod: goMod0 + "replace k8s.io/klog/v2 => ./klog\n", imp: "k8s.io/klog/v2"},
		{name: "not required", goMod: goMod0, imp: "example.org/x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := GoModRequirement(golang.ParseGoMod([]byte(tt.goMod)), tt.imp)

			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}
