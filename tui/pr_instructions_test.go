package tui

import (
	"testing"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/stretchr/testify/assert"
)

func TestPRDataParamsCarryInstructions(t *testing.T) {
	m := &Model{
		config:            config.New("", config.Data{}),
		instructionValues: []string{"Be brief.", "Mention migrations."},
	}

	assert.Equal(t, []string{"Be brief.", "Mention migrations."}, m.prDataParams().instructions)
}
