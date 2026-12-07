package app

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func watchTabsModel(active, other bool) Model {
	m := basePush80Model()
	m.watchMode = active
	m.watchTickGen = 3
	m.watchInterval = 1
	m.tabs = []TabState{{watchMode: other}, {watchMode: active}}
	m.activeTab = 1
	return m
}

func TestWatchTickKeepsChainWhileAnotherTabWatches(t *testing.T) {
	m := watchTabsModel(false, true)

	_, cmd := m.updateWatchTick(watchTickMsg{gen: 3})

	assert.NotNil(t, cmd, "switching back to the watched tab must find a live chain")
}

func TestWatchTickEndsChainWhenNoTabWatches(t *testing.T) {
	m := watchTabsModel(false, false)

	_, cmd := m.updateWatchTick(watchTickMsg{gen: 3})

	assert.Nil(t, cmd)
}

func TestWatchOffKeepsChainWhileAnotherTabWatches(t *testing.T) {
	m := watchTabsModel(true, true)

	ret, _ := m.handleKeyWatchMode()

	assert.False(t, ret.(Model).watchMode)
	assert.Equal(t, uint64(3), ret.(Model).watchTickGen)
}

func TestWatchOffRetiresChainWhenNoTabWatches(t *testing.T) {
	m := watchTabsModel(true, false)

	ret, _ := m.handleKeyWatchMode()

	assert.Equal(t, uint64(4), ret.(Model).watchTickGen)
}
