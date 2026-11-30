// Breathing LED — пример аппаратного плагина OpenQuasar: плавная синусоидальная
// подсветка через YASS (Yandex Station SDK). По умолчанию работает в mock-режиме;
// флаг -real открывает реальное железо через детекцию YASS.
package main

import (
	"context"
	"flag"
	"fmt"
	"math"
	"os"
	"os/signal"
	"syscall"
	"time"

	"openquasar/client/hardware"
)

func main() {
	realHW := flag.Bool("real", false, "открыть реальное устройство через детекцию YASS (по умолчанию mock)")
	model := flag.String("model", "", "явная модель станции (station-lite, station-mini, ...)")
	flag.Parse()

	fmt.Println("=== OpenQuasar SDK Example: Breathing LED ===")

	// 1. Открытие устройства через YASS
	dev, err := hardware.Open(hardware.Options{Model: *model, Mock: !*realHW})
	if err != nil {
		fmt.Printf("Ошибка открытия устройства: %v\n", err)
		os.Exit(1)
	}
	defer dev.Close()

	// 2. Доступ к аппаратному HAL YASS
	h := dev.HAL()

	fmt.Printf("[*] Обнаружена колонка: %s (%s, platform: %s)\n", h.Name(), h.ID(), h.Platform())

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	fmt.Println("[*] Запуск эффекта плавного синусоидального «дыхания» подсветки...")
	fmt.Println("[*] Нажмите Ctrl+C для выхода")

	ticker := time.NewTicker(20 * time.Millisecond) // 50 FPS
	defer ticker.Stop()

	var step float64
	for {
		select {
		case <-ctx.Done():
			_ = h.LED().SetRGB(0, 0, 0)
			fmt.Println("\n[*] Анимация остановлена, светодиоды выключены.")
			return
		case <-ticker.C:
			// Синусоидальное изменение яркости от 0 до 255
			factor := (math.Sin(step) + 1.0) / 2.0 // 0.0 .. 1.0
			r := uint8(100.0 * factor)
			g := uint8(50.0 * factor)
			b := uint8(255.0 * factor)

			_ = h.LED().SetRGB(r, g, b)
			step += 0.05
		}
	}
}
