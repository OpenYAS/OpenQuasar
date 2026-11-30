//go:build linux

package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"

	"openquasar/client/internal/control"
	"openquasar/client/pkg/alarms"
	"openquasar/client/pkg/alice"
	"openquasar/client/pkg/media"
	"openquasar/client/pkg/spotter"
	"github.com/OpenYAS/yass"
	"github.com/OpenYAS/yass/pkg/hal"
)

// Linux input ioctl definitions
const (
	EVIOCGNAME_256 = 0x80ff4506 // _IOC(_IOC_READ, 'E', 0x06, 256)
	EVIOCGSW_64    = 0x8008451b // _IOC(_IOC_READ, 'E', 0x1b, 8)
)

func main() {
	fmt.Println("================================================================================")
	fmt.Println("   OpenQuasar — Station Lite Hardware Input / Evdev Diagnostic Tool")
	fmt.Println("================================================================================")

	// 1. Raw Evdev Device Inspection
	devices := []string{"/dev/input/event0", "/dev/input/event1"}
	for _, devPath := range devices {
		fmt.Printf("\n--- Inspecting %s ---\n", devPath)
		fd, err := syscall.Open(devPath, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			fmt.Printf("  [FAIL] Cannot open %s: %v\n", devPath, err)
			continue
		}
		defer syscall.Close(fd)
		fmt.Printf("  [OK] Successfully opened %s (fd=%d)\n", devPath, fd)

		// Name ioctl
		var nameBuf [256]byte
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(EVIOCGNAME_256), uintptr(unsafe.Pointer(&nameBuf[0])))
		if errno == 0 {
			name := cstring(nameBuf[:])
			fmt.Printf("  Device Name: %q\n", name)
		} else {
			fmt.Printf("  [WARN] EVIOCGNAME ioctl error: %v\n", errno)
		}

		// Current key states via EVIOCGKEY
		var keyState [16]byte // 128 bits
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(0x80104518), uintptr(unsafe.Pointer(&keyState[0])))
		if errno == 0 {
			fmt.Printf("  Current Key Bitmask (first 128 keys): %x\n", keyState)
			// Check key 113 (KEY_MUTE), 114 (VOLUMEDOWN), 115 (VOLUMEUP)
			// Key 113: byte index 113/8 = 14, bit 113%8 = 1
			// Key 114: byte index 114/8 = 14, bit 114%8 = 2
			// Key 115: byte index 115/8 = 14, bit 115%8 = 3
			byte14 := keyState[14]
			fmt.Printf("    Byte 14 (keys 112..119): 0x%02x\n", byte14)
			fmt.Printf("    KEY_MUTE (113):       %v\n", (byte14&(1<<1)) != 0)
			fmt.Printf("    KEY_VOLUMEDOWN (114): %v\n", (byte14&(1<<2)) != 0)
			fmt.Printf("    KEY_VOLUMEUP (115):   %v\n", (byte14&(1<<3)) != 0)
		} else {
			fmt.Printf("  [WARN] EVIOCGKEY ioctl error: %v\n", errno)
		}

		// Current switch states via EVIOCGSW
		var swState [8]byte
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(EVIOCGSW_64), uintptr(unsafe.Pointer(&swState[0])))
		if errno == 0 {
			fmt.Printf("  Current Switch Bitmask: %x\n", swState)
			// SW_MUTE = 14. byte 14/8 = 1, bit 14%8 = 6
			byte1 := swState[1]
			fmt.Printf("    SW_MUTE (14): %v\n", (byte1&(1<<6)) != 0)
		} else {
			fmt.Printf("  [INFO] EVIOCGSW ioctl errno: %v (device does not export EV_SW)\n", errno)
		}

		// Try reading any queued events non-blockingly
		readBuf := make([]byte, 128)
		n, err := syscall.Read(fd, readBuf)
		if err == nil && n > 0 {
			fmt.Printf("  [EVENT DATA FOUND IN BUFFER] Read %d bytes!\n", n)
			fmt.Printf("    Hex: %x\n", readBuf[:n])
			// Check if n is a multiple of 16 or 24
			if n%24 == 0 {
				fmt.Printf("    Size matches 64-bit struct input_event (24 bytes per event, count=%d)\n", n/24)
				for i := 0; i < n/24; i++ {
					ev := readBuf[i*24 : (i+1)*24]
					typ := binary.LittleEndian.Uint16(ev[16:18])
					code := binary.LittleEndian.Uint16(ev[18:20])
					val := int32(binary.LittleEndian.Uint32(ev[20:24]))
					fmt.Printf("      Event %d: type=%d, code=%d, value=%d\n", i, typ, code, val)
				}
			} else if n%16 == 0 {
				fmt.Printf("    Size matches 32-bit struct input_event (16 bytes per event, count=%d)\n", n/16)
				for i := 0; i < n/16; i++ {
					ev := readBuf[i*16 : (i+1)*16]
					typ := binary.LittleEndian.Uint16(ev[8:10])
					code := binary.LittleEndian.Uint16(ev[10:12])
					val := int32(binary.LittleEndian.Uint32(ev[12:16]))
					fmt.Printf("      Event %d: type=%d, code=%d, value=%d\n", i, typ, code, val)
				}
			} else {
				fmt.Printf("    [WARN] Read %d bytes, not multiple of 16 or 24!\n", n)
			}
		} else {
			fmt.Printf("  No pending unread events in buffer (%v)\n", err)
		}
	}

	// 2. YASS Hardware Layer Inspection
	fmt.Println("\n================================================================================")
	fmt.Println("   YASS Subsystem Initialization & Hub Subscription")
	fmt.Println("================================================================================")

	inst, err := yass.Open(yass.Options{})
	if err != nil {
		fmt.Printf("[FATAL] yass.Open: %v\n", err)
		os.Exit(1)
	}
	defer inst.Close()

	halInst := inst.HAL()
	inputCtrl := halInst.Input()
	audioCtrl := halInst.Audio()
	ledCtrl := halInst.LED()

	fmt.Printf("[YASS] Platform: %s, Device: %s\n", halInst.Platform(), halInst.Name())
	fmt.Printf("[YASS] Initial InputController.IsMicMuted(): %v\n", inputCtrl.IsMicMuted())
	curVol, _ := audioCtrl.Volume()
	fmt.Printf("[YASS] Initial AudioController.Volume(): %d%%\n", curVol)

	// Subscribe to InputHub
	hub := inst.InputHub()
	if hub == nil {
		fmt.Println("[FATAL] inst.InputHub() is nil!")
		os.Exit(1)
	}
	fmt.Println("[YASS] InputHub successfully acquired!")

	hubCtx, hubCancel := context.WithCancel(context.Background())
	defer hubCancel()

	sub, err := hub.Subscribe(hubCtx)
	if err != nil {
		fmt.Printf("[FATAL] hub.Subscribe: %v\n", err)
		os.Exit(1)
	}
	defer sub.Close()
	fmt.Println("[YASS] Successfully subscribed to InputHub events channel!")

	// 3. OpenQuasar ButtonController Integration Test
	fmt.Println("\n================================================================================")
	fmt.Println("   OpenQuasar ButtonController Wiring & Dispatch Test")
	fmt.Println("================================================================================")

	mediaPlayer := media.NewMediaPlayer(nil, nil, ledCtrl, nil)
	timerMgr := alarms.NewTimerManager(nil, nil, ledCtrl, nil)
	aliceCoord := alice.NewCoordinator(nil, nil, nil, nil, nil)
	spotterEng := spotter.NewEngine(spotter.SpotterConfig{Enabled: false}, nil, nil)

	btnCtrl := control.NewButtonController(control.Deps{
		Hub:        hub,
		Audio:      audioCtrl,
		Indicators: ledCtrl,
		Timers:     timerMgr,
		Media:      mediaPlayer,
		Alice:      aliceCoord,
		Spotter:    spotterEng,
	})

	if err := btnCtrl.Start(hubCtx); err != nil {
		fmt.Printf("[FAIL] btnCtrl.Start: %v\n", err)
	} else {
		fmt.Println("[PASS] ButtonController started and subscribed to InputHub!")
	}
	defer btnCtrl.Stop()

	// 4. Test Programmatic Button Dispatch to verify ButtonController logic
	fmt.Println("\n>>> Testing ButtonController reactions to synthetic hal.InputEvent:")

	// Test Volume Up
	beforeVol, _ := audioCtrl.Volume()
	btnCtrl.HandleEvent(hal.InputEvent{
		Button:  hal.ButtonVolumeUp,
		Pressed: true,
		Time:    time.Now(),
	})
	afterVol, _ := audioCtrl.Volume()
	fmt.Printf("  ButtonVolumeUp: before=%d%%, after=%d%% (delta=%+d%%)\n", beforeVol, afterVol, afterVol-beforeVol)
	if afterVol > beforeVol || (beforeVol == 100 && afterVol == 100) {
		fmt.Println("  [PASS] Volume Up correctly incremented audio volume!")
	} else {
		fmt.Println("  [FAIL] Volume Up did not increment audio volume")
	}

	// Test Volume Down
	btnCtrl.HandleEvent(hal.InputEvent{
		Button:  hal.ButtonVolumeDown,
		Pressed: true,
		Time:    time.Now(),
	})
	afterDownVol, _ := audioCtrl.Volume()
	fmt.Printf("  ButtonVolumeDown: before=%d%%, after=%d%% (delta=%+d%%)\n", afterVol, afterDownVol, afterDownVol-afterVol)
	if afterDownVol < afterVol || (afterVol == 0 && afterDownVol == 0) {
		fmt.Println("  [PASS] Volume Down correctly decremented audio volume!")
	} else {
		fmt.Println("  [FAIL] Volume Down did not decrement audio volume")
	}

	// Restore safe 15% volume
	_ = audioCtrl.SetVolume(15)
	restored, _ := audioCtrl.Volume()
	fmt.Printf("  [SAFETY] Volume reset to %d%%\n", restored)

	// Test Mic Mute toggle
	btnCtrl.HandleEvent(hal.InputEvent{
		Button:  hal.ButtonMicMute,
		Pressed: true,
		Time:    time.Now(),
	})
	fmt.Printf("  ButtonMicMute pressed=true -> aliceCoord.IsMicMuted: %v\n", aliceCoord.IsMicMuted())
	if aliceCoord.IsMicMuted() {
		fmt.Println("  [PASS] Coordinator correctly transitioned to muted state!")
	} else {
		fmt.Println("  [FAIL] Coordinator did not transition to muted state")
	}

	btnCtrl.HandleEvent(hal.InputEvent{
		Button:  hal.ButtonMicMute,
		Pressed: false,
		Time:    time.Now(),
	})
	fmt.Printf("  ButtonMicMute pressed=false -> aliceCoord.IsMicMuted: %v\n", aliceCoord.IsMicMuted())
	if !aliceCoord.IsMicMuted() {
		fmt.Println("  [PASS] Coordinator correctly transitioned to unmuted state!")
	} else {
		fmt.Println("  [FAIL] Coordinator did not transition to unmuted state")
	}

	// 5. Watch for any real physical events for 5 seconds
	fmt.Println("\n================================================================================")
	fmt.Println("   Monitoring live InputHub events for 5 seconds...")
	fmt.Println("================================================================================")
	watchTimer := time.NewTimer(5 * time.Second)
	defer watchTimer.Stop()

	select {
	case ev, ok := <-sub.Events:
		if ok {
			fmt.Printf("  [LIVE PHYSICAL EVENT DETECTED!] Button: %s, Pressed: %v, Time: %v\n",
				ev.Button, ev.Pressed, ev.Time)
		}
	case <-watchTimer.C:
		fmt.Println("  No physical button presses detected during 5s window (expected if unattended).")
	}

	fmt.Println("\n[COMPLETE] Input diagnostics completed successfully.")
}

func cstring(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}
