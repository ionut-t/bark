package golang

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
)

// defLabels returns defs as "path:line name", with their label if any.
func defLabels(defs []Def) []string {
	var out []string
	for _, d := range defs {
		s := d.Path + ":" + strconv.Itoa(d.Line) + " " + d.Name
		if d.Label != "" {
			s += " (" + d.Label + ")"
		}
		out = append(out, s)
	}

	return out
}

func TestChecker_Definitions(t *testing.T) {
	// A call through an interface is the interface, with the method read,
	// and its implementations one step further; a type from outside the
	// repository is unknown and left out.
	app := "package app\n\n" +
		"import (\n\t\"example.com/m/store\"\n\t\"github.com/x/log\"\n)\n\n" +
		"func Run(s store.Store, l log.Logger) {\n" +
		"\t_ = s.Load(\"k\")\n" +
		"}\n"
	repo := memRepo{
		"go.mod": "module example.com/m\n",
		"store/store.go": "package store\n\n" +
			"type Store interface {\n\tLoad(key string) Value\n}\n\n" +
			"type Value struct{}\n",
		"store/disk.go": "package store\n\n" +
			"type Disk struct{}\n\n" +
			"func (d *Disk) Load(key string) Value {\n\treturn Value{}\n}\n",
		"app/app.go": app,
	}
	c := newChecker(t, repo, "app")

	got := c.Definitions(map[string]map[int]bool{"app/app.go": {8: true, 9: true}})

	assert.Equal(t, []string{"store/store.go:3 Store"}, defLabels(got.Types))
	assert.Equal(t, []string{"store/store.go:3 Store"}, defLabels(got.Calls))
	assert.Equal(t, map[string]bool{"Load": true}, got.Calls[0].Accessed)
	assert.Equal(t, []Span{{Start: 4, End: 4}}, got.Calls[0].Members["Load"])
	assert.Equal(t, []string{
		"store/disk.go:5 Load (Disk.Load implements Store.Load)",
		"store/store.go:7 Value",
	}, defLabels(got.Deeper))
}

func TestChecker_IncompleteInterfaceHasNoImplementations(t *testing.T) {
	// An interface that embeds one from outside the repository may declare
	// any method: what implements it can't be told.
	app := "package app\n\nimport \"example.com/m/store\"\n\nfunc Run(s store.Store) {\n\ts.Load()\n}\n"
	repo := memRepo{
		"go.mod": "module example.com/m\n",
		"store/store.go": "package store\n\nimport \"io\"\n\n" +
			"type Store interface {\n\tio.Closer\n\tLoad()\n}\n",
		"store/disk.go": "package store\n\ntype Disk struct{}\n\nfunc (d *Disk) Load() {}\n\nfunc (d *Disk) Close() error { return nil }\n",
		"app/app.go":    app,
	}
	c := newChecker(t, repo, "app")

	got := c.Definitions(map[string]map[int]bool{"app/app.go": {6: true}})

	assert.Equal(t, []string{"store/store.go:5 Store"}, defLabels(got.Calls))
	assert.Empty(t, got.Deeper)
}

func TestChecker_TestHelpersImplementNothingForProductionCalls(t *testing.T) {
	// Fakes in a test helper file (test_helpers.go) aren't implementations
	// a production call reaches.
	app := "package app\n\nimport \"example.com/m/flags\"\n\nfunc Run(f flags.Flags) {\n\tf.On()\n}\n"
	repo := memRepo{
		"go.mod":                "module example.com/m\n",
		"flags/flags.go":        "package flags\n\ntype Flags interface {\n\tOn() bool\n}\n",
		"flags/manager.go":      "package flags\n\ntype Manager struct{}\n\nfunc (m *Manager) On() bool {\n\treturn true\n}\n",
		"store/test_helpers.go": "package store\n\ntype fakeFlags struct{}\n\nfunc (f *fakeFlags) On() bool {\n\treturn true\n}\n",
		"app/app.go":            app,
	}
	c := newChecker(t, repo, "app")

	got := c.Definitions(map[string]map[int]bool{"app/app.go": {6: true}})

	assert.Equal(t, []string{"flags/manager.go:5 On (Manager.On implements Flags.On)"}, defLabels(got.Deeper))
}
