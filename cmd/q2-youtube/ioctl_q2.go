//go:build mipsle || mips

package main

const hciGetDevInfo = 0x400448d3 // _IOR('H', 211, int), with MIPS's direction bits
