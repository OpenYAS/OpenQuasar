package skills

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"openquasar/client/internal/russian"
)

const maxExprDepth = 32

var (
	cardinalPrefix       = regexp.MustCompile(`^([\p{Cyrillic}]+)(?:\s+([\p{Cyrillic}]+))?`)
	errInvalidExpression = errors.New("некорректное математическое выражение")
	errDivisionByZero    = errors.New("деление на ноль невозможно")
	errUnknownUnit       = errors.New("неизвестная единица измерения")
	errIncompatibleUnits = errors.New("несовместимые единицы измерения")
)

type tokenKind int

const (
	tokEOF tokenKind = iota
	tokNum
	tokPlus
	tokMinus
	tokMul
	tokDiv
	tokMod
	tokPow
	tokLParen
	tokRParen
)

type calcToken struct {
	kind tokenKind
	val  float64
}

func tokenizeExpr(raw string) ([]calcToken, error) {
	s := normalizeCalcInput(raw)
	if s == "" || len(s) > 256 {
		return nil, errInvalidExpression
	}
	var toks []calcToken
	for i := 0; i < len(s); {
		r := rune(s[i])
		if unicode.IsSpace(r) {
			i++
			continue
		}
		if (s[i] >= '0' && s[i] <= '9') || s[i] == '.' {
			j := i
			dots := 0
			for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || s[j] == '.') {
				if s[j] == '.' {
					dots++
					if dots > 1 {
						return nil, errInvalidExpression
					}
				}
				j++
			}
			v, err := strconv.ParseFloat(s[i:j], 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, errInvalidExpression
			}
			toks = append(toks, calcToken{kind: tokNum, val: v})
			i = j
			continue
		}
		switch s[i] {
		case '+':
			toks = append(toks, calcToken{kind: tokPlus})
		case '-':
			toks = append(toks, calcToken{kind: tokMinus})
		case '*', 'x':
			toks = append(toks, calcToken{kind: tokMul})
		case '/':
			toks = append(toks, calcToken{kind: tokDiv})
		case '%':
			toks = append(toks, calcToken{kind: tokMod})
		case '^':
			toks = append(toks, calcToken{kind: tokPow})
		case '(':
			toks = append(toks, calcToken{kind: tokLParen})
		case ')':
			toks = append(toks, calcToken{kind: tokRParen})
		default:
			words := cardinalPrefix.FindStringSubmatch(s[i:])
			if words == nil {
				return nil, errInvalidExpression
			}
			n, consumed, ok := russian.ParseInt(words[1:])
			if !ok {
				return nil, errInvalidExpression
			}
			toks = append(toks, calcToken{kind: tokNum, val: float64(n)})
			if consumed == 2 {
				i += len(words[0])
			} else {
				i += len(words[1])
			}
			continue
		}
		i++
	}
	toks = append(toks, calcToken{kind: tokEOF})
	return toks, nil
}

func normalizeCalcInput(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	repl := strings.NewReplacer(
		",", ".",
		"×", "*",
		"÷", "/",
		"−", "-",
		"плюс", " + ",
		"минус", " - ",
		"умножить на", " * ",
		"умножить", " * ",
		"разделить на", " / ",
		"делить на", " / ",
		"поделить на", " / ",
		"остаток от деления на", " % ",
		"в степени", " ^ ",
	)
	return repl.Replace(s)
}

// EvalExpression evaluates a safe arithmetic expression (+ - * / % ^ and parentheses).
// It rejects shell escapes, arbitrary identifiers, overflow, NaN, and division by zero.
func EvalExpression(expr string) (float64, error) {
	if pctVal, ok, err := tryPercentOfPhrase(expr); ok {
		return pctVal, err
	}
	toks, err := tokenizeExpr(expr)
	if err != nil {
		return 0, err
	}
	p := &exprParser{toks: toks}
	res, err := p.parseAddSub(0)
	if err != nil {
		return 0, err
	}
	if p.peek().kind != tokEOF {
		return 0, errInvalidExpression
	}
	if math.IsNaN(res) || math.IsInf(res, 0) {
		return 0, errInvalidExpression
	}
	return res, nil
}

func tryPercentOfPhrase(raw string) (float64, bool, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, ",", ".")
	fields := strings.Fields(s)
	// Handle "<pct> % от <base>" or "<pct> процентов от <base>"
	for i, f := range fields {
		if f == "от" && i > 0 && i+1 < len(fields) {
			pctToken := strings.TrimSuffix(fields[i-1], "%")
			if i >= 2 && strings.HasPrefix(fields[i-1], "процент") {
				pctToken = fields[i-2]
			} else if strings.HasSuffix(fields[i-1], "%") {
				pctToken = strings.TrimSuffix(fields[i-1], "%")
			} else {
				continue
			}
			pct, err1 := strconv.ParseFloat(pctToken, 64)
			baseExpr := strings.Join(fields[i+1:], " ")
			if err1 == nil {
				base, err2 := EvalExpression(baseExpr)
				if err2 != nil {
					return 0, true, err2
				}
				return (pct / 100.0) * base, true, nil
			}
		}
	}
	return 0, false, nil
}

type exprParser struct {
	toks []calcToken
	pos  int
}

func (p *exprParser) peek() calcToken {
	if p.pos >= len(p.toks) {
		return calcToken{kind: tokEOF}
	}
	return p.toks[p.pos]
}

func (p *exprParser) next() calcToken {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *exprParser) parseAddSub(depth int) (float64, error) {
	if depth > maxExprDepth {
		return 0, errInvalidExpression
	}
	left, err := p.parseMulDiv(depth + 1)
	if err != nil {
		return 0, err
	}
	for {
		switch p.peek().kind {
		case tokPlus:
			p.next()
			right, err := p.parseMulDiv(depth + 1)
			if err != nil {
				return 0, err
			}
			left += right
		case tokMinus:
			p.next()
			right, err := p.parseMulDiv(depth + 1)
			if err != nil {
				return 0, err
			}
			left -= right
		default:
			return left, nil
		}
	}
}

func (p *exprParser) parseMulDiv(depth int) (float64, error) {
	if depth > maxExprDepth {
		return 0, errInvalidExpression
	}
	left, err := p.parsePow(depth + 1)
	if err != nil {
		return 0, err
	}
	for {
		switch p.peek().kind {
		case tokMul:
			p.next()
			right, err := p.parsePow(depth + 1)
			if err != nil {
				return 0, err
			}
			left *= right
		case tokDiv:
			p.next()
			right, err := p.parsePow(depth + 1)
			if err != nil {
				return 0, err
			}
			if right == 0 {
				return 0, errDivisionByZero
			}
			left /= right
		case tokMod:
			p.next()
			right, err := p.parsePow(depth + 1)
			if err != nil {
				return 0, err
			}
			if right == 0 {
				return 0, errDivisionByZero
			}
			left = math.Mod(left, right)
		default:
			return left, nil
		}
	}
}

func (p *exprParser) parsePow(depth int) (float64, error) {
	if depth > maxExprDepth {
		return 0, errInvalidExpression
	}
	left, err := p.parseUnary(depth + 1)
	if err != nil {
		return 0, err
	}
	if p.peek().kind == tokPow {
		p.next()
		right, err := p.parsePow(depth + 1)
		if err != nil {
			return 0, err
		}
		if math.Abs(right) > 1024 {
			return 0, errInvalidExpression
		}
		return math.Pow(left, right), nil
	}
	return left, nil
}

func (p *exprParser) parseUnary(depth int) (float64, error) {
	if depth > maxExprDepth {
		return 0, errInvalidExpression
	}
	switch p.peek().kind {
	case tokPlus:
		p.next()
		return p.parseUnary(depth + 1)
	case tokMinus:
		p.next()
		v, err := p.parseUnary(depth + 1)
		return -v, err
	default:
		return p.parsePrimary(depth + 1)
	}
}

func (p *exprParser) parsePrimary(depth int) (float64, error) {
	if depth > maxExprDepth {
		return 0, errInvalidExpression
	}
	tok := p.next()
	switch tok.kind {
	case tokNum:
		return tok.val, nil
	case tokLParen:
		v, err := p.parseAddSub(depth + 1)
		if err != nil {
			return 0, err
		}
		if p.next().kind != tokRParen {
			return 0, errInvalidExpression
		}
		return v, nil
	default:
		return 0, errInvalidExpression
	}
}

// FormatCalcNumber formats floating point outputs compactly without trailing zeros.
func FormatCalcNumber(v float64) string {
	if math.Abs(v-math.Round(v)) < 1e-9 && math.Abs(v) < 1e15 {
		return strconv.FormatInt(int64(math.Round(v)), 10)
	}
	s := strconv.FormatFloat(v, 'f', 4, 64)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	if s == "-0" {
		s = "0"
	}
	return s
}

type unitDef struct {
	kind  string
	scale float64 // ratio to dimension base unit (m, g, ml, m/s, bytes)
	label string
}

var unitTable = map[string]unitDef{
	// Length (base: meter)
	"mm": {kind: "length", scale: 0.001, label: "мм"}, "мм": {kind: "length", scale: 0.001, label: "мм"},
	"миллиметр": {kind: "length", scale: 0.001, label: "мм"}, "миллиметра": {kind: "length", scale: 0.001, label: "мм"}, "миллиметры": {kind: "length", scale: 0.001, label: "мм"}, "миллиметров": {kind: "length", scale: 0.001, label: "мм"},
	"cm": {kind: "length", scale: 0.01, label: "см"}, "см": {kind: "length", scale: 0.01, label: "см"},
	"сантиметр": {kind: "length", scale: 0.01, label: "см"}, "сантиметра": {kind: "length", scale: 0.01, label: "см"}, "сантиметры": {kind: "length", scale: 0.01, label: "см"}, "сантиметров": {kind: "length", scale: 0.01, label: "см"},
	"m": {kind: "length", scale: 1, label: "м"}, "м": {kind: "length", scale: 1, label: "м"},
	"метр": {kind: "length", scale: 1, label: "м"}, "метра": {kind: "length", scale: 1, label: "м"}, "метры": {kind: "length", scale: 1, label: "м"}, "метров": {kind: "length", scale: 1, label: "м"},
	"km": {kind: "length", scale: 1000, label: "км"}, "км": {kind: "length", scale: 1000, label: "км"},
	"километр": {kind: "length", scale: 1000, label: "км"}, "километра": {kind: "length", scale: 1000, label: "км"}, "километры": {kind: "length", scale: 1000, label: "км"}, "километров": {kind: "length", scale: 1000, label: "км"},
	"in": {kind: "length", scale: 0.0254, label: "дюйм."}, "дюйм": {kind: "length", scale: 0.0254, label: "дюйм."}, "дюйма": {kind: "length", scale: 0.0254, label: "дюйм."}, "дюймы": {kind: "length", scale: 0.0254, label: "дюйм."}, "дюймов": {kind: "length", scale: 0.0254, label: "дюйм."},
	"ft": {kind: "length", scale: 0.3048, label: "фут."}, "фут": {kind: "length", scale: 0.3048, label: "фут."}, "фута": {kind: "length", scale: 0.3048, label: "фут."}, "футы": {kind: "length", scale: 0.3048, label: "фут."}, "футов": {kind: "length", scale: 0.3048, label: "фут."},
	"yd": {kind: "length", scale: 0.9144, label: "ярд."}, "ярд": {kind: "length", scale: 0.9144, label: "ярд."}, "ярды": {kind: "length", scale: 0.9144, label: "ярд."}, "ярдов": {kind: "length", scale: 0.9144, label: "ярд."},
	"mi": {kind: "length", scale: 1609.344, label: "мил."}, "миля": {kind: "length", scale: 1609.344, label: "мил."}, "мили": {kind: "length", scale: 1609.344, label: "мил."}, "миль": {kind: "length", scale: 1609.344, label: "мил."},

	// Mass (base: gram)
	"mg": {kind: "mass", scale: 0.001, label: "мг"}, "мг": {kind: "mass", scale: 0.001, label: "мг"},
	"g": {kind: "mass", scale: 1, label: "г"}, "г": {kind: "mass", scale: 1, label: "г"},
	"грамм": {kind: "mass", scale: 1, label: "г"}, "грамма": {kind: "mass", scale: 1, label: "г"}, "граммы": {kind: "mass", scale: 1, label: "г"}, "граммов": {kind: "mass", scale: 1, label: "г"},
	"kg": {kind: "mass", scale: 1000, label: "кг"}, "кг": {kind: "mass", scale: 1000, label: "кг"},
	"килограмм": {kind: "mass", scale: 1000, label: "кг"}, "килограмма": {kind: "mass", scale: 1000, label: "кг"}, "килограммы": {kind: "mass", scale: 1000, label: "кг"}, "килограммов": {kind: "mass", scale: 1000, label: "кг"},
	"lb": {kind: "mass", scale: 453.59237, label: "фунт."}, "фунт": {kind: "mass", scale: 453.59237, label: "фунт."}, "фунта": {kind: "mass", scale: 453.59237, label: "фунт."}, "фунты": {kind: "mass", scale: 453.59237, label: "фунт."}, "фунтов": {kind: "mass", scale: 453.59237, label: "фунт."},
	"oz": {kind: "mass", scale: 28.349523125, label: "унц."}, "унция": {kind: "mass", scale: 28.349523125, label: "унц."}, "унции": {kind: "mass", scale: 28.349523125, label: "унц."}, "унций": {kind: "mass", scale: 28.349523125, label: "унц."},

	// Volume (base: ml)
	"ml": {kind: "volume", scale: 1, label: "мл"}, "мл": {kind: "volume", scale: 1, label: "мл"},
	"миллилитр": {kind: "volume", scale: 1, label: "мл"}, "миллилитра": {kind: "volume", scale: 1, label: "мл"}, "миллилитры": {kind: "volume", scale: 1, label: "мл"}, "миллилитров": {kind: "volume", scale: 1, label: "мл"},
	"l": {kind: "volume", scale: 1000, label: "л"}, "л": {kind: "volume", scale: 1000, label: "л"},
	"литр": {kind: "volume", scale: 1000, label: "л"}, "литра": {kind: "volume", scale: 1000, label: "л"}, "литры": {kind: "volume", scale: 1000, label: "л"}, "литров": {kind: "volume", scale: 1000, label: "л"},
	"gal": {kind: "volume", scale: 3785.411784, label: "галл."}, "галлон": {kind: "volume", scale: 3785.411784, label: "галл."}, "галлона": {kind: "volume", scale: 3785.411784, label: "галл."}, "галлоны": {kind: "volume", scale: 3785.411784, label: "галл."}, "галлонов": {kind: "volume", scale: 3785.411784, label: "галл."},

	// Speed (base: m/s)
	"mps": {kind: "speed", scale: 1, label: "м/с"}, "м/с": {kind: "speed", scale: 1, label: "м/с"},
	"kmh": {kind: "speed", scale: 1.0 / 3.6, label: "км/ч"}, "км/ч": {kind: "speed", scale: 1.0 / 3.6, label: "км/ч"},
	"mph": {kind: "speed", scale: 0.44704, label: "миль/ч"}, "миль/ч": {kind: "speed", scale: 0.44704, label: "миль/ч"},

	// Data size (base: byte)
	"b": {kind: "data", scale: 1, label: "Б"}, "байт": {kind: "data", scale: 1, label: "Б"},
	"kb": {kind: "data", scale: 1000, label: "КБ"}, "кб": {kind: "data", scale: 1000, label: "КБ"},
	"kib": {kind: "data", scale: 1024, label: "КиБ"}, "киб": {kind: "data", scale: 1024, label: "КиБ"},
	"mb": {kind: "data", scale: 1e6, label: "МБ"}, "мб": {kind: "data", scale: 1e6, label: "МБ"}, "мегабайт": {kind: "data", scale: 1e6, label: "МБ"},
	"mib": {kind: "data", scale: 1 << 20, label: "МиБ"}, "миб": {kind: "data", scale: 1 << 20, label: "МиБ"},
	"gb": {kind: "data", scale: 1e9, label: "ГБ"}, "гб": {kind: "data", scale: 1e9, label: "ГБ"}, "гигабайт": {kind: "data", scale: 1e9, label: "ГБ"},
	"gib": {kind: "data", scale: 1 << 30, label: "ГиБ"}, "гиб": {kind: "data", scale: 1 << 30, label: "ГиБ"},

	// Temperature (special handling)
	"c": {kind: "temp", label: "°C"}, "с": {kind: "temp", label: "°C"}, "цельсий": {kind: "temp", label: "°C"}, "цельсия": {kind: "temp", label: "°C"},
	"f": {kind: "temp", label: "°F"}, "фаренгейт": {kind: "temp", label: "°F"}, "фаренгейта": {kind: "temp", label: "°F"},
	"k": {kind: "temp", label: "K"}, "кельвин": {kind: "temp", label: "K"}, "кельвина": {kind: "temp", label: "K"},
}

func tempCanonical(u string) string {
	switch strings.ToLower(strings.TrimSpace(u)) {
	case "c", "с", "цельсий", "цельсия":
		return "c"
	case "f", "фаренгейт", "фаренгейта":
		return "f"
	case "k", "кельвин", "кельвина":
		return "k"
	default:
		return ""
	}
}

// ConvertUnits converts scalar values across matching unit dimensions.
func ConvertUnits(value float64, fromUnit, toUnit string) (float64, string, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, "", errInvalidExpression
	}
	fKey := strings.ToLower(strings.TrimSpace(fromUnit))
	tKey := strings.ToLower(strings.TrimSpace(toUnit))
	fDef, fOK := unitTable[fKey]
	tDef, tOK := unitTable[tKey]
	if !fOK || !tOK {
		return 0, "", errUnknownUnit
	}
	if fDef.kind != tDef.kind {
		return 0, "", fmt.Errorf("%w: %s и %s", errIncompatibleUnits, fDef.label, tDef.label)
	}
	if fDef.kind == "temp" {
		var c float64
		switch tempCanonical(fKey) {
		case "c":
			c = value
		case "f":
			c = (value - 32.0) * 5.0 / 9.0
		case "k":
			c = value - 273.15
		}
		var out float64
		switch tempCanonical(tKey) {
		case "c":
			out = c
		case "f":
			out = c*9.0/5.0 + 32.0
		case "k":
			out = c + 273.15
		}
		return out, tDef.label, nil
	}
	base := value * fDef.scale
	return base / tDef.scale, tDef.label, nil
}
