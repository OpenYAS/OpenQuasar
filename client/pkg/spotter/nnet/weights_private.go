//go:build openquasar_embedded_spotter

package nnet

import _ "embed"

//go:embed alisa.oqmw
var privateAlisaOQMW []byte

func init() {
	embeddedAlisaOQMW = privateAlisaOQMW
}
