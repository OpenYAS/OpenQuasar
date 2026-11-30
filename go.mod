module openquasar

go 1.26.0

require (
	github.com/OpenYAS/yass v0.3.0-alpha.1
	github.com/gorilla/websocket v1.5.3
	github.com/hajimehoshi/go-mp3 v0.3.4
	gopkg.in/yaml.v3 v3.0.1
	modernc.org/sqlite v1.36.3
)

// Build from the exact gitlink (YASS_REVISION), including in the full source archive.
replace github.com/OpenYAS/yass => ./third_party/yass

require (
	github.com/pion/opus v0.1.0
	golang.org/x/sys v0.49.0
)

require (
	github.com/dustin/go-humanize v1.0.1 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.20 // indirect
	github.com/ncruces/go-strftime v0.1.9 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	golang.org/x/exp v0.0.0-20230315142452-642cacee5cc0 // indirect
	modernc.org/libc v1.61.13 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.8.2 // indirect
)
