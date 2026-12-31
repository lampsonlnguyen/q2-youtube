//go:build !mipsle && !mips

package main

const hciGetDevInfo = 0x800448d3 // _IOR('H', 211, int)
