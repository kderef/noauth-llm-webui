package tools

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
)

// Expressions come from the model, possibly steered by a web page, so their
// length and the size of powers are limited.
const (
	maxExprBytes = 500
	maxPowerBits = 8192
	exactDigits  = 40 // longer whole numbers are rounded
	maxDecimals  = 15
)

var errTooLarge = errors.New("the numbers are too large")

// calculate works out an expression. Fractions are used throughout, so
// 0.1 + 0.2 is 0.3; only roots, logarithms and the like are rounded. The result
// is just a number, starting with ≈ if it was rounded.
func calculate(expr string) (string, error) {
	if len(expr) > maxExprBytes {
		return "", errors.New("the expression is too long, split it up")
	}
	expr = strings.NewReplacer("**", "^", "×", "*", "·", "*", "÷", "/", "−", "-", "π", "pi", "√", "sqrt").Replace(expr)
	p := &calcParser{in: expr}
	v, err := p.sum()
	if err != nil {
		return "", err
	}
	if p.peek() != 0 {
		return "", p.unexpected()
	}
	return formatNumber(v), nil
}

func formatNumber(v *big.Rat) string {
	if v.IsInt() {
		if s := v.Num().String(); len(s) <= exactDigits {
			return s
		}
	} else if n, exact := v.FloatPrec(); exact && n <= maxDecimals {
		return v.FloatString(n)
	}
	return "≈ " + new(big.Float).SetPrec(128).SetRat(v).Text('g', maxDecimals)
}

// calcParser reads and computes an expression in one go, one method per level
// of precedence.
type calcParser struct {
	in  string
	pos int
}

// peek returns the next character that is not a space, or 0 at the end.
func (p *calcParser) peek() byte {
	for p.pos < len(p.in) && strings.IndexByte(" \t\r\n", p.in[p.pos]) >= 0 {
		p.pos++
	}
	if p.pos == len(p.in) {
		return 0
	}
	return p.in[p.pos]
}

func (p *calcParser) accept(c byte) bool {
	if p.peek() != c {
		return false
	}
	p.pos++
	return true
}

func (p *calcParser) unexpected() error {
	switch p.peek() {
	case 0:
		return errors.New("the expression ends too early")
	case '%':
		return errors.New("% is not supported: write 12% as 12/100, and a remainder as mod(a, b)")
	case ',':
		return errors.New("write numbers without thousands separators and with a decimal point")
	}
	// Never quote the expression: only numbers and fixed text leave this function.
	return fmt.Errorf("unexpected character at position %d; write every multiplication as *", p.pos+1)
}

func (p *calcParser) sum() (*big.Rat, error) {
	left, err := p.product()
	for err == nil {
		op := p.peek()
		if op != '+' && op != '-' {
			break
		}
		p.pos++
		var right *big.Rat
		if right, err = p.product(); err != nil {
			break
		}
		if op == '-' {
			right.Neg(right)
		}
		left.Add(left, right)
	}
	return left, err
}

func (p *calcParser) product() (*big.Rat, error) {
	left, err := p.unary()
	for err == nil {
		op := p.peek()
		if op != '*' && op != '/' {
			break
		}
		p.pos++
		var right *big.Rat
		if right, err = p.unary(); err != nil {
			break
		}
		if op == '/' {
			if right.Sign() == 0 {
				return nil, errors.New("division by zero")
			}
			right.Inv(right)
		}
		left.Mul(left, right)
	}
	return left, err
}

// unary binds looser than a power: -2^2 is -4.
func (p *calcParser) unary() (*big.Rat, error) {
	if p.accept('+') {
		return p.unary()
	}
	if p.accept('-') {
		v, err := p.unary()
		if err != nil {
			return nil, err
		}
		return v.Neg(v), nil
	}
	base, err := p.atom()
	if err != nil || !p.accept('^') {
		return base, err
	}
	exp, err := p.unary() // right to left: 2^3^2 is 2^9
	if err != nil {
		return nil, err
	}
	return power(base, exp)
}

func (p *calcParser) atom() (*big.Rat, error) {
	c := p.peek()
	switch {
	case c == '(':
		p.pos++
		v, err := p.sum()
		if err == nil && !p.accept(')') {
			err = p.unexpected()
		}
		return v, err
	case c == '.' || isDigit(c):
		return p.number()
	case isLetter(c):
		start := p.pos
		for p.pos < len(p.in) && (isLetter(p.in[p.pos]) || isDigit(p.in[p.pos])) {
			p.pos++
		}
		return p.named(strings.ToLower(p.in[start:p.pos]))
	}
	return nil, p.unexpected()
}

func isDigit(c byte) bool  { return c >= '0' && c <= '9' }
func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

func (p *calcParser) digits() {
	for p.pos < len(p.in) && isDigit(p.in[p.pos]) {
		p.pos++
	}
}

func (p *calcParser) number() (*big.Rat, error) {
	start := p.pos
	p.digits()
	if p.pos < len(p.in) && p.in[p.pos] == '.' {
		p.pos++
		p.digits()
	}
	// An exponent, as in 1.5e6. Kept short, as 1e999999999 would fill the memory.
	if rest := p.in[p.pos:]; len(rest) > 0 && rest[0]|0x20 == 'e' {
		mark := p.pos
		p.pos++
		if p.pos < len(p.in) && (p.in[p.pos] == '+' || p.in[p.pos] == '-') {
			p.pos++
		}
		first := p.pos
		p.digits()
		if p.pos == first {
			p.pos = mark // not an exponent after all
		} else if p.pos-first > 3 {
			return nil, errTooLarge
		}
	}
	v, ok := new(big.Rat).SetString(p.in[start:p.pos])
	if !ok {
		return nil, fmt.Errorf("unreadable number at position %d", start+1)
	}
	return v, nil
}

func power(base, exp *big.Rat) (*big.Rat, error) {
	if !exp.IsInt() {
		b, _ := base.Float64()
		e, _ := exp.Float64()
		return fromFloat(math.Pow(b, e))
	}
	if base.Sign() == 0 && exp.Sign() < 0 {
		return nil, errors.New("division by zero")
	}
	n := new(big.Int).Abs(exp.Num())
	bits := int64(max(base.Num().BitLen(), base.Denom().BitLen()))
	if bits > 1 && (!n.IsInt64() || n.Int64() > maxPowerBits/bits) {
		return nil, errTooLarge
	}
	if bits <= 1 { // 0, 1 or -1: only whether the exponent is even matters
		if n.Sign() != 0 {
			n.SetInt64(2 - int64(n.Bit(0)))
		}
	}
	v := new(big.Rat).SetFrac(new(big.Int).Exp(base.Num(), n, nil), new(big.Int).Exp(base.Denom(), n, nil))
	if exp.Sign() < 0 {
		v.Inv(v)
	}
	return v, nil
}

func fromFloat(f float64) (*big.Rat, error) {
	if math.IsNaN(f) {
		return nil, errors.New("this has no real result")
	}
	if math.IsInf(f, 0) {
		return nil, errTooLarge
	}
	return new(big.Rat).SetFloat64(f), nil
}

var floatFuncs = map[string]func(float64) float64{
	"sqrt": math.Sqrt, "exp": math.Exp, "ln": math.Log, "log": math.Log10, "log10": math.Log10,
	"sin": math.Sin, "cos": math.Cos, "tan": math.Tan,
	"asin": math.Asin, "acos": math.Acos, "atan": math.Atan,
}

// named computes a constant or a function call.
func (p *calcParser) named(name string) (*big.Rat, error) {
	switch name {
	case "pi":
		return fromFloat(math.Pi)
	case "e":
		return fromFloat(math.E)
	}
	unknown := errors.New("unknown name; there are no variables, only pi, e, sqrt, abs, round, floor, ceil, min, max, mod, " +
		"exp, ln, log, sin, cos, tan, asin, acos and atan")
	if !p.accept('(') {
		return nil, unknown
	}
	var args []*big.Rat
	for {
		v, err := p.sum()
		if err != nil {
			return nil, err
		}
		args = append(args, v)
		if p.accept(')') {
			break
		}
		if !p.accept(',') {
			return nil, p.unexpected()
		}
	}
	x := args[0]
	wrongCount := fmt.Errorf("wrong number of values for a function, got %d", len(args))

	switch name {
	case "min", "max":
		for _, v := range args[1:] {
			if (v.Cmp(x) < 0) == (name == "min") {
				x = v
			}
		}
		return x, nil
	case "mod":
		if len(args) != 2 {
			return nil, wrongCount
		}
		if args[1].Sign() == 0 {
			return nil, errors.New("division by zero")
		}
		whole := floor(new(big.Rat).Quo(x, args[1]))
		return x.Sub(x, whole.Mul(whole, args[1])), nil
	case "round":
		places := 0
		if len(args) == 2 {
			n, err := strconv.Atoi(args[1].RatString())
			if err != nil || n < 0 || n > maxDecimals {
				return nil, fmt.Errorf("round takes 0 to %d decimals", maxDecimals)
			}
			places = n
		} else if len(args) > 2 {
			return nil, wrongCount
		}
		x.SetString(x.FloatString(places)) // rounds halves away from zero
		return x, nil
	}

	if len(args) != 1 {
		return nil, wrongCount
	}
	switch name {
	case "abs":
		return x.Abs(x), nil
	case "floor":
		return floor(x), nil
	case "ceil":
		v := floor(x.Neg(x))
		return v.Neg(v), nil
	}
	if fn := floatFuncs[name]; fn != nil {
		f, _ := x.Float64()
		return fromFloat(fn(f))
	}
	return nil, unknown
}

func floor(x *big.Rat) *big.Rat {
	return new(big.Rat).SetInt(new(big.Int).Div(x.Num(), x.Denom())) // Div rounds down, as Denom is positive
}
