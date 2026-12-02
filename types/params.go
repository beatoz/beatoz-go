package types

type ForkBlocks struct {
	BTIP27Block int64
	BTIP35Block int64
	BTIP45Block int64
	BTIP48Block int64
	BTIP60Block int64
	BTIP61Block int64
	BTIP62Block int64
	BTIP63Block int64
	BTIP64Block int64
}

var (
	devnetForkBlocks = ForkBlocks{
		// all forks are enabled
	}
	testnetForkBlocks = ForkBlocks{
		BTIP27Block: 194_850,
		BTIP35Block: 194_850,
		BTIP45Block: 1_000_000,
		BTIP48Block: 1_000_000,
		BTIP60Block: 1_000_000,
		BTIP61Block: 1_000_000,
		BTIP62Block: 1_000_000,
		BTIP63Block: 1_000_000,
		BTIP64Block: 1_000_000,
	}

	mainnetForkBlocks = ForkBlocks{
		// all forks are enabled
	}

	chainForkBlocks = map[string]ForkBlocks{
		"0xbea700": devnetForkBlocks,
		"0xbea701": testnetForkBlocks,
		"0xbea702": mainnetForkBlocks,
	}
)

func IsBTIP27(chainId string, height int64) bool {
	h0 := int64(0)
	if forkBlocks, ok := chainForkBlocks[chainId]; ok {
		h0 = forkBlocks.BTIP27Block
	}
	// If there is no forkBlocks then `h0` is 0; BTIP27 is enabled by default.
	return isBlockForked(h0, height)
}

func IsBTIP35(chainId string, height int64) bool {
	h0 := int64(0)
	if forkBlocks, ok := chainForkBlocks[chainId]; ok {
		h0 = forkBlocks.BTIP35Block
	}
	// If there is no forkBlocks then `h0` is 0; BTIP27 is enabled by default.
	return isBlockForked(h0, height)
}

func IsBTIP45(chainId string, height int64) bool {
	h0 := int64(0)
	if forkBlocks, ok := chainForkBlocks[chainId]; ok {
		h0 = forkBlocks.BTIP45Block
	}
	// If there is no forkBlocks then `h0` is 0; BTIP45 is enabled by default.
	return isBlockForked(h0, height)
}

func IsBTIP48(chainId string, height int64) bool {
	h0 := int64(0)
	if forkBlocks, ok := chainForkBlocks[chainId]; ok {
		h0 = forkBlocks.BTIP48Block
	}
	// If there is no forkBlocks then `h0` is 0; BTIP48 is enabled by default.
	return isBlockForked(h0, height)
}

func IsBTIP60(chainId string, height int64) bool {
	h0 := int64(0)
	if forkBlocks, ok := chainForkBlocks[chainId]; ok {
		h0 = forkBlocks.BTIP60Block
	}
	// If there is no forkBlocks then `h0` is 0; BTIP60 is enabled by default.
	return isBlockForked(h0, height)
}

func IsBTIP61(chainId string, height int64) bool {
	h0 := int64(0)
	if forkBlocks, ok := chainForkBlocks[chainId]; ok {
		h0 = forkBlocks.BTIP61Block
	}
	// If there is no forkBlocks then `h0` is 0; BTIP61 is enabled by default.
	return isBlockForked(h0, height)
}

func IsBTIP62(chainId string, height int64) bool {
	h0 := int64(0)
	if forkBlocks, ok := chainForkBlocks[chainId]; ok {
		h0 = forkBlocks.BTIP62Block
	}
	// If there is no forkBlocks then `h0` is 0; BTIP62 is enabled by default.
	return isBlockForked(h0, height)
}

func IsBTIP63(chainId string, height int64) bool {
	h0 := int64(0)
	if forkBlocks, ok := chainForkBlocks[chainId]; ok {
		h0 = forkBlocks.BTIP63Block
	}
	// If there is no forkBlocks then `h0` is 0; BTIP63 is enabled by default.
	return isBlockForked(h0, height)
}

func IsBTIP64(chainId string, height int64) bool {
	h0 := int64(0)
	if forkBlocks, ok := chainForkBlocks[chainId]; ok {
		h0 = forkBlocks.BTIP64Block
	}
	// If there is no forkBlocks then `h0` is 0; BTIP64 is enabled by default.
	return isBlockForked(h0, height)
}

func isBlockForked(h0, head int64) bool {
	// If `h0` is `0`, any `head` is forked.
	return h0 <= head
}
