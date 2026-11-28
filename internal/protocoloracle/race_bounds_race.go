// SPDX-License-Identifier: MPL-2.0

//go:build race

package protocoloracle

func scheduledRaceShardLimit(total int) int {
	return min(2, total)
}
