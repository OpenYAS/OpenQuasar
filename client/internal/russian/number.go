// Package russian parses Russian number words used by local voice commands.
package russian

import "strconv"

var rusUnits = map[string]int{
	"ноль": 0, "нуль": 0,
	"один": 1, "одна": 1, "одну": 1, "одного": 1,
	"два": 2, "две": 2, "двух": 2,
	"три": 3, "трех": 3,
	"четыре": 4, "четырех": 4,
	"пять": 5, "пяти": 5,
	"шесть": 6, "шести": 6,
	"семь": 7, "семи": 7,
	"восемь": 8, "восьми": 8,
	"девять": 9, "девяти": 9,
	"десять": 10, "десяти": 10,
	"одиннадцать": 11, "двенадцать": 12, "тринадцать": 13, "четырнадцать": 14,
	"пятнадцать": 15, "шестнадцать": 16, "семнадцать": 17, "восемнадцать": 18, "девятнадцать": 19,
}

var rusTens = map[string]int{
	"двадцать": 20, "тридцать": 30, "сорок": 40, "пятьдесят": 50,
	"шестьдесят": 60, "семьдесят": 70, "восемьдесят": 80, "девяносто": 90,
	"сто": 100,
}

// ParseInt parses a non-negative decimal token or a supported Russian cardinal.
func ParseInt(tokens []string) (val int, consumed int, ok bool) {
	if len(tokens) == 0 {
		return 0, 0, false
	}
	if n, err := strconv.Atoi(tokens[0]); err == nil && n >= 0 {
		return n, 1, true
	}
	if u, hit := rusUnits[tokens[0]]; hit {
		return u, 1, true
	}
	if t, hit := rusTens[tokens[0]]; hit {
		if t < 100 && len(tokens) > 1 {
			if u, uhit := rusUnits[tokens[1]]; uhit && u >= 1 && u <= 9 {
				return t + u, 2, true
			}
		}
		return t, 1, true
	}
	return 0, 0, false
}
