package main

import (
	"encoding/binary"
	"math"
	"os"
)

func main() {
	sampleRate := 48000
	freq := 440.0
	duration := 1.0
	numSamples := int(float64(sampleRate) * duration)
	buf := make([]byte, numSamples*4) // 48kHz stereo 16-bit
	amp := 2000.0                     // ~6% of max 32767

	for i := 0; i < numSamples; i++ {
		t := float64(i) / float64(sampleRate)
		val := int16(amp * math.Sin(2*math.Pi*freq*t))
		binary.LittleEndian.PutUint16(buf[i*4:], uint16(val))
		binary.LittleEndian.PutUint16(buf[i*4+2:], uint16(val))
	}

	if err := os.WriteFile("tone48k.raw", buf, 0644); err != nil {
		panic(err)
	}

	// Also generate 16kHz mono (same 440Hz tone, 1 sec)
	buf16k := make([]byte, 16000*2)
	for i := 0; i < 16000; i++ {
		t := float64(i) / 16000.0
		val := int16(amp * math.Sin(2*math.Pi*freq*t))
		binary.LittleEndian.PutUint16(buf16k[i*2:], uint16(val))
	}
	if err := os.WriteFile("tone16k.raw", buf16k, 0644); err != nil {
		panic(err)
	}
}
