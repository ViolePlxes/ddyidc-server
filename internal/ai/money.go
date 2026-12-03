package ai

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// MicroYuan 以"微元"（1e-6 元）整数存储单价与成本，避免浮点算钱。
// 数据库列为 decimal(14,6)，JSON 输出 6 位小数字符串。
// 面向客户的账单金额仍是分（Yuan），由 MicroYuan 四舍五入后写入。
type MicroYuan int64

func (v MicroYuan) String() string {
	n := int64(v)
	sign := ""
	if n < 0 {
		sign = "-"
		n = -n
	}
	return fmt.Sprintf("%s%d.%06d", sign, n/1_000_000, n%1_000_000)
}

func (v MicroYuan) Value() (driver.Value, error) {
	if v > 99_999_999_999_999 || v < -99_999_999_999_999 {
		return nil, errors.New("金额超出范围")
	}
	return v.String(), nil
}

func (v MicroYuan) GormDataType() string         { return "decimal(14,6)" }
func (v MicroYuan) MarshalJSON() ([]byte, error) { return json.Marshal(v.String()) }

func (v *MicroYuan) UnmarshalJSON(b []byte) error {
	raw := string(b)
	if len(b) > 0 && b[0] == '"' {
		if e := json.Unmarshal(b, &raw); e != nil {
			return e
		}
	}
	return v.parse(raw)
}

func (v *MicroYuan) Scan(value any) error {
	switch n := value.(type) {
	case []byte:
		return v.parse(string(n))
	case string:
		return v.parse(n)
	case int64:
		return v.parse(strconv.FormatInt(n, 10))
	case nil:
		*v = 0
		return nil
	default:
		return errors.New("金额数据库类型无效")
	}
}

func (v *MicroYuan) parse(raw string) error {
	raw = strings.TrimSpace(raw)
	negative := false
	if strings.HasPrefix(raw, "-") {
		negative, raw = true, raw[1:]
	}
	parts := strings.Split(raw, ".")
	if len(parts) > 2 || parts[0] == "" {
		return errors.New("金额格式无效")
	}
	for _, p := range parts {
		if p == "" {
			return errors.New("金额格式无效")
		}
		for _, c := range p {
			if c < '0' || c > '9' {
				return errors.New("金额格式无效")
			}
		}
	}
	whole, e := strconv.ParseInt(parts[0], 10, 64)
	if e != nil || whole > 99_999_999 {
		return errors.New("金额超出范围")
	}
	var fraction int64
	if len(parts) == 2 {
		f := parts[1]
		if len(f) > 6 {
			// 超出精度只允许是 0，拒绝静默截断。
			if strings.TrimRight(f[6:], "0") != "" {
				return errors.New("金额最多六位小数")
			}
			f = f[:6]
		}
		f += strings.Repeat("0", 6-len(f))
		fraction, _ = strconv.ParseInt(f, 10, 64)
	}
	result := whole*1_000_000 + fraction
	if negative {
		result = -result
	}
	*v = MicroYuan(result)
	return nil
}

// per1kCost 按"每 1 千 token 单价"计算成本；四舍五入到微元。
func per1kCost(tokens int64, pricePer1k MicroYuan) MicroYuan {
	if tokens <= 0 || pricePer1k == 0 {
		return 0
	}
	// tokens*price/1000，先除后乘会丢精度，这里用整数乘法后四舍五入。
	raw := tokens * int64(pricePer1k)
	return MicroYuan(roundDiv(raw, 1000))
}

// roundDiv 对有符号整数做四舍五入除法（除数>0）。
func roundDiv(value, divisor int64) int64 {
	if divisor <= 0 {
		return 0
	}
	if value >= 0 {
		return (value + divisor/2) / divisor
	}
	return -((-value + divisor/2) / divisor)
}

// Fen 把微元四舍五入为分（最小货币单位）。
func (v MicroYuan) Fen() int64 { return roundDiv(int64(v), 10_000) }

// Yuan 以分为内部单位，SQL/JSON 边界为两位小数元。
type Yuan int64

func (v Yuan) String() string {
	n := int64(v)
	sign := ""
	if n < 0 {
		sign, n = "-", -n
	}
	return fmt.Sprintf("%s%d.%02d", sign, n/100, n%100)
}

func (v Yuan) Value() (driver.Value, error) {
	if v > 99_999_999_999_999 || v < -99_999_999_999_999 {
		return nil, errors.New("金额超出范围")
	}
	return v.String(), nil
}

func (v Yuan) GormDataType() string         { return "decimal(14,2)" }
func (v Yuan) MarshalJSON() ([]byte, error) { return json.Marshal(v.String()) }

func (v *Yuan) UnmarshalJSON(b []byte) error {
	raw := string(b)
	if len(b) > 0 && b[0] == '"' {
		if e := json.Unmarshal(b, &raw); e != nil {
			return e
		}
	}
	return v.parse(raw)
}

func (v *Yuan) Scan(value any) error {
	switch n := value.(type) {
	case []byte:
		return v.parse(string(n))
	case string:
		return v.parse(n)
	case int64:
		return v.parse(strconv.FormatInt(n, 10))
	case nil:
		*v = 0
		return nil
	default:
		return errors.New("金额数据库类型无效")
	}
}

func (v *Yuan) parse(raw string) error {
	raw = strings.TrimSpace(raw)
	negative := false
	if strings.HasPrefix(raw, "-") {
		negative, raw = true, raw[1:]
	}
	parts := strings.Split(raw, ".")
	if len(parts) > 2 || parts[0] == "" {
		return errors.New("金额格式无效")
	}
	for _, p := range parts {
		if p == "" {
			return errors.New("金额格式无效")
		}
		for _, c := range p {
			if c < '0' || c > '9' {
				return errors.New("金额格式无效")
			}
		}
	}
	whole, e := strconv.ParseInt(parts[0], 10, 64)
	if e != nil || whole > 99_999_999_999 {
		return errors.New("金额超出范围")
	}
	var fraction int64
	if len(parts) == 2 {
		f := parts[1]
		if len(f) > 2 {
			if strings.TrimRight(f[2:], "0") != "" {
				return errors.New("金额最多两位小数")
			}
			f = f[:2]
		}
		f += strings.Repeat("0", 2-len(f))
		fraction, _ = strconv.ParseInt(f, 10, 64)
	}
	result := whole*100 + fraction
	if negative {
		result = -result
	}
	*v = Yuan(result)
	return nil
}
