package speech

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	reURLOrHost  = regexp.MustCompile(`https?://\S+|\b\d{1,3}(?:\.\d{1,3}){3}\b`)
	reDateDotRU  = regexp.MustCompile(`(^|[\s(])(\d{1,2})\.(\d{2})\.(\d{4})(?:([ \t]+года))?($|[\s,.;:!?)"»])`)
	reVersion    = regexp.MustCompile(`(?i)\bv\d+(?:\.\d+)+(?:[-+][0-9a-z.-]+)?\b|\b\d+(?:\.\d+){2,}(?:[-+][0-9a-z.-]+)?\b`)
	reTimeColon  = regexp.MustCompile(`(^|[\s(])([01]?\d|2[0-3]):([0-5]\d)($|[\s,.;:!?)"»])`)
	reTempUnit   = regexp.MustCompile(`(-?\d+(?:[.,]\d+)?)\s*(?:°\s*[cCсС]?|℃)`)
	reNumWithU   = regexp.MustCompile(`(-?\d+(?:[.,]\d+)?)\s*(%|₽|руб\.|км/ч|м/с|мм\s+рт\.\s*ст\.|кг|км|мин|сек|ч|м|г)($|[\s,.;:!?)"»])`)
	reStandalone = regexp.MustCompile(`-?\d+(?:[.,]\d+)?`)
)

// encodeToken encodes a placeholder index using uppercase Latin letters only so
// numeric regexes never touch protected spans like URLs or IPv4 addresses.
func encodePlaceholder(idx int) string {
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	var b strings.Builder
	b.WriteString("\x00PROT")
	if idx == 0 {
		b.WriteByte('A')
	} else {
		var tmp [8]byte
		pos := len(tmp)
		for n := idx; n > 0; n /= 26 {
			pos--
			tmp[pos] = letters[n%26]
		}
		b.Write(tmp[pos:])
	}
	b.WriteString("\x00")
	return b.String()
}

// NormalizeTextRU converts common Russian TTS hazards (clock times, DD.MM.YYYY
// dates, percentages, units, decimals, negative numbers, and cardinal integers)
// into spoken Russian phrases while leaving URLs, IPv4 addresses, and plain prose
// untouched.
func NormalizeTextRU(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return trimmed
	}

	var protected []string
	protect := func(m string) string {
		tok := encodePlaceholder(len(protected))
		protected = append(protected, m)
		return tok
	}
	out := reURLOrHost.ReplaceAllStringFunc(trimmed, protect)

	out = strings.NewReplacer(
		"—", ", ",
		"–", ", ",
		"«", "",
		"»", "",
		"№", " номер ",
	).Replace(out)

	// Dates DD.MM.YYYY
	out = reDateDotRU.ReplaceAllStringFunc(out, func(m string) string {
		sub := reDateDotRU.FindStringSubmatch(m)
		if len(sub) != 7 {
			return m
		}
		day, _ := strconv.Atoi(sub[2])
		month, _ := strconv.Atoi(sub[3])
		year, _ := strconv.Atoi(sub[4])
		if day < 1 || day > 31 || month < 1 || month > 12 || year < 1000 || year > 2999 {
			return m
		}
		return sub[1] + spellRussianDay(day) + " " + ruMonthsGenitive[month] + " " + spellRussianInt(year, false) + " года" + sub[6]
	})

	out = reVersion.ReplaceAllStringFunc(out, protect)

	// Times HH:MM
	out = reTimeColon.ReplaceAllStringFunc(out, func(m string) string {
		sub := reTimeColon.FindStringSubmatch(m)
		if len(sub) != 5 {
			return m
		}
		h, _ := strconv.Atoi(sub[2])
		minVal, _ := strconv.Atoi(sub[3])
		return sub[1] + spellRussianInt(h, false) + " " + pluralRU(h, "час", "часа", "часов") + " " +
			spellRussianInt(minVal, true) + " " + pluralRU(minVal, "минута", "минуты", "минут") + sub[4]
	})

	// Temperature with ° / ℃ / °C
	out = reTempUnit.ReplaceAllStringFunc(out, func(m string) string {
		sub := reTempUnit.FindStringSubmatch(m)
		if len(sub) != 2 {
			return m
		}
		numWords, lastInt, hasFrac := spellRussianNumberString(sub[1], false)
		unit := "градусов"
		if !hasFrac {
			unit = pluralRU(lastInt, "градус", "градуса", "градусов")
		}
		if strings.ContainsAny(m, "cCсС℃") {
			unit += " Цельсия"
		}
		return numWords + " " + unit
	})

	// Numbers followed by measurement units
	out = reNumWithU.ReplaceAllStringFunc(out, func(m string) string {
		sub := reNumWithU.FindStringSubmatch(m)
		if len(sub) != 4 {
			return m
		}
		unit := strings.Join(strings.Fields(sub[2]), " ")
		fem := unit == "мин" || unit == "сек"
		numWords, lastInt, hasFrac := spellRussianNumberString(sub[1], fem)
		return numWords + " " + formatUnitRU(unit, lastInt, hasFrac) + sub[3]
	})

	// Standalone numbers
	out = reStandalone.ReplaceAllStringFunc(out, func(m string) string {
		words, _, _ := spellRussianNumberString(m, false)
		return words
	})

	// Restore protected spans (URLs / IPv4)
	for i, orig := range protected {
		out = strings.ReplaceAll(out, encodePlaceholder(i), orig)
	}

	return strings.Join(strings.FieldsFunc(out, unicode.IsSpace), " ")
}

func formatUnitRU(unit string, n int, hasFrac bool) string {
	pick := func(one, few, many string) string {
		if hasFrac {
			return few
		}
		return pluralRU(n, one, few, many)
	}
	switch unit {
	case "%":
		return pick("процент", "процента", "процентов")
	case "км/ч":
		return pick("километр в час", "километра в час", "километров в час")
	case "м/с":
		return pick("метр в секунду", "метра в секунду", "метров в секунду")
	case "мм рт. ст.":
		return pick("миллиметр ртутного столба", "миллиметра ртутного столба", "миллиметров ртутного столба")
	case "руб.", "₽":
		return pick("рубль", "рубля", "рублей")
	case "кг":
		return pick("килограмм", "килограмма", "килограммов")
	case "км":
		return pick("километр", "километра", "километров")
	case "мин":
		return pick("минута", "минуты", "минут")
	case "сек":
		return pick("секунда", "секунды", "секунд")
	case "ч":
		return pick("час", "часа", "часов")
	case "м":
		return pick("метр", "метра", "метров")
	case "г":
		return pick("грамм", "грамма", "граммов")
	default:
		return unit
	}
}

func pluralRU(n int, one, few, many string) string {
	if n < 0 {
		n = -n
	}
	mod100 := n % 100
	if mod100 >= 11 && mod100 <= 14 {
		return many
	}
	switch n % 10 {
	case 1:
		return one
	case 2, 3, 4:
		return few
	default:
		return many
	}
}

var ruMonthsGenitive = [13]string{
	"", "января", "февраля", "марта", "апреля", "мая", "июня",
	"июля", "августа", "сентября", "октября", "ноября", "декабря",
}

func spellRussianDay(day int) string {
	ordinals := [...]string{
		"", "первое", "второе", "третье", "четвёртое", "пятое", "шестое", "седьмое", "восьмое", "девятое",
		"десятое", "одиннадцатое", "двенадцатое", "тринадцатое", "четырнадцатое", "пятнадцатое", "шестнадцатое",
		"семнадцатое", "восемнадцатое", "девятнадцатое", "двадцатое",
	}
	switch {
	case day <= 20:
		return ordinals[day]
	case day == 30:
		return "тридцатое"
	default:
		return ruTens[day/10] + " " + ordinals[day%10]
	}
}

func spellRussianNumberString(raw string, fem bool) (words string, absInt int, hasFrac bool) {
	neg := strings.HasPrefix(raw, "-")
	s := strings.TrimPrefix(raw, "-")
	sep := ""
	if strings.Contains(s, ",") {
		sep = ","
	} else if strings.Contains(s, ".") {
		sep = "."
	}
	if sep != "" {
		parts := strings.SplitN(s, sep, 2)
		whole, err1 := strconv.Atoi(parts[0])
		fracStr := parts[1]
		frac, err2 := strconv.Atoi(fracStr)
		if err1 == nil && err2 == nil && whole >= 0 && whole <= 999999999 && len(fracStr) <= 3 {
			var b strings.Builder
			if neg {
				b.WriteString("минус ")
			}
			b.WriteString(spellRussianInt(whole, true))
			b.WriteString(" ")
			b.WriteString(pluralRU(whole, "целая", "целых", "целых"))
			b.WriteString(" ")
			b.WriteString(spellRussianInt(frac, true))
			b.WriteString(" ")
			switch len(fracStr) {
			case 1:
				b.WriteString(pluralRU(frac, "десятая", "десятых", "десятых"))
			case 2:
				b.WriteString(pluralRU(frac, "сотая", "сотых", "сотых"))
			default:
				b.WriteString(pluralRU(frac, "тысячная", "тысячных", "тысячных"))
			}
			return b.String(), whole, true
		}
		return raw, 0, true
	}

	val, err := strconv.Atoi(s)
	if err != nil || val < 0 || val > 999999999 {
		return raw, 0, false
	}
	if neg && val > 0 {
		return "минус " + spellRussianInt(val, fem), val, false
	}
	return spellRussianInt(val, fem), val, false
}

var (
	ruHundreds = [10]string{"", "сто", "двести", "триста", "четыреста", "пятьсот", "шестьсот", "семьсот", "восемьсот", "девятьсот"}
	ruTens     = [10]string{"", "", "двадцать", "тридцать", "сорок", "пятьдесят", "шестьдесят", "семьдесят", "восемьдесят", "девяносто"}
	ruTeens    = [10]string{"десять", "одиннадцать", "двенадцать", "тринадцать", "четырнадцать", "пятнадцать", "шестнадцать", "семнадцать", "восемнадцать", "девятнадцать"}
	ruUnitsM   = [10]string{"", "один", "два", "три", "четыре", "пять", "шесть", "семь", "восемь", "девять"}
	ruUnitsF   = [10]string{"", "одна", "две", "три", "четыре", "пять", "шесть", "семь", "восемь", "девять"}
)

func spellRussianInt(n int, fem bool) string {
	if n == 0 {
		return "ноль"
	}
	if n < 0 {
		return "минус " + spellRussianInt(-n, fem)
	}
	var parts []string
	if millions := n / 1000000; millions > 0 {
		parts = append(parts, spellTriad(millions, false), pluralRU(millions, "миллион", "миллиона", "миллионов"))
		n %= 1000000
	}
	if thousands := n / 1000; thousands > 0 {
		parts = append(parts, spellTriad(thousands, true), pluralRU(thousands, "тысяча", "тысячи", "тысяч"))
		n %= 1000
	}
	if n > 0 {
		parts = append(parts, spellTriad(n, fem))
	}
	return strings.Join(parts, " ")
}

func spellTriad(n int, fem bool) string {
	var parts []string
	if h := n / 100; h > 0 {
		parts = append(parts, ruHundreds[h])
	}
	rem := n % 100
	if rem >= 10 && rem <= 19 {
		parts = append(parts, ruTeens[rem-10])
	} else {
		if t := rem / 10; t >= 2 {
			parts = append(parts, ruTens[t])
		}
		if u := rem % 10; u > 0 {
			if fem {
				parts = append(parts, ruUnitsF[u])
			} else {
				parts = append(parts, ruUnitsM[u])
			}
		}
	}
	return strings.Join(parts, " ")
}
