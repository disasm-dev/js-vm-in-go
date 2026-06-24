// A minimal register-based JavaScript VM compiler, written for the
// "Writing a JavaScript VM in Go - Part 1" article. It parses a small JS
// subset with go-fast, compiles to Lua-style register bytecode, serializes
// that to a binary blob, XOR-encrypts + base64-encodes it, and emits a
// self-contained JS interpreter (handler-table dispatch) that runs it.
package main

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/t14raptor/go-fast/ast"
	"github.com/t14raptor/go-fast/parser"
	"github.com/t14raptor/go-fast/token"
)

// Instruction set (Lua-flavored register machine)
const (
	LOADK = iota // R[A] = K[B]        load constant
	MOVE         // R[A] = R[B]
	ADD          // R[A] = R[B] + R[C]
	SUB          // R[A] = R[B] - R[C]
	MUL          // R[A] = R[B] * R[C]
	LE           // R[A] = R[B] <= R[C] ? 1 : 0
	LT           // R[A] = R[B] <  R[C] ? 1 : 0
	JMP          // pc = A
	JMPF         // if (!R[A]) pc = B
	PRINT        // console.log(R[A])
	HALT
)

type Instr struct{ Op, A, B, C int }

// Per-build XOR key. Fixed here so the output is reproducible; a real build
// would randomise it per output.
var xorKey = []byte{0x9e, 0x37, 0x4f, 0xc1}

// Compiler
type Compiler struct {
	consts []float64
	code   []Instr
	vars   map[string]int
	nvars  int
	top    int // next free scratch register
}

// emit appends an instruction and returns its index (used for back-patching).
func (c *Compiler) emit(op, a, b, cc int) int {
	c.code = append(c.code, Instr{op, a, b, cc})
	return len(c.code) - 1
}

// konst interns a literal in the constants table and returns its index.
func (c *Compiler) konst(v float64) int {
	for i, k := range c.consts {
		if k == v {
			return i
		}
	}
	c.consts = append(c.consts, v)
	return len(c.consts) - 1
}

// declare gives a variable a permanent register.
func (c *Compiler) declare(name string) int {
	r := c.nvars
	c.nvars++
	c.vars[name] = r
	c.top = c.nvars
	return r
}

func (c *Compiler) alloc() int { r := c.top; c.top++; return r } // scratch

// Statements
func (c *Compiler) stmt(s ast.Stmt) {
	switch n := s.(type) {
	case *ast.VariableDeclaration:
		for _, d := range n.List {
			name := d.Target.Target.(*ast.Identifier).Name
			r := c.declare(name)
			if d.Initializer != nil && d.Initializer.Expr != nil {
				c.expr(d.Initializer.Expr, r)
			}
		}
	case *ast.ExpressionStatement:
		c.exprStmt(n.Expression.Expr)
	case *ast.BlockStatement:
		for _, st := range n.List {
			c.stmt(st.Stmt)
			c.top = c.nvars
		}
	case *ast.WhileStatement:
		top := len(c.code)
		cond := c.operand(n.Test.Expr)
		jmpf := c.emit(JMPF, cond, 0, 0)
		c.top = c.nvars
		c.stmt(n.Body.Stmt)
		c.emit(JMP, top, 0, 0)
		c.code[jmpf].B = len(c.code)
	case *ast.IfStatement:
		cond := c.operand(n.Test.Expr)
		jmpf := c.emit(JMPF, cond, 0, 0)
		c.top = c.nvars
		c.stmt(n.Consequent.Stmt)
		c.code[jmpf].B = len(c.code)
	default:
		panic(fmt.Sprintf("unhandled statement %T", s))
	}
	c.top = c.nvars
}

func (c *Compiler) exprStmt(e ast.Expr) {
	switch n := e.(type) {
	case *ast.AssignExpression:
		name := n.Left.Expr.(*ast.Identifier).Name
		c.expr(n.Right.Expr, c.vars[name])
	case *ast.CallExpression:
		if isConsoleLog(n.Callee.Expr) && len(n.ArgumentList) == 1 {
			a := c.operand(n.ArgumentList[0].Expr)
			c.emit(PRINT, a, 0, 0)
			return
		}
		panic("only console.log(x) is supported")
	default:
		c.expr(e, c.alloc())
	}
}

// Expressions. expr compiles e and leaves the result in register dest.
func (c *Compiler) expr(e ast.Expr, dest int) {
	switch n := e.(type) {
	case *ast.NumberLiteral:
		c.emit(LOADK, dest, c.konst(n.Value), 0)
	case *ast.Identifier:
		if r := c.vars[n.Name]; r != dest {
			c.emit(MOVE, dest, r, 0)
		}
	case *ast.BinaryExpression:
		b := c.operand(n.Left.Expr)
		cc := c.operand(n.Right.Expr)
		c.emit(binop(n.Operator), dest, b, cc)
	case *ast.AssignExpression:
		name := n.Left.Expr.(*ast.Identifier).Name
		r := c.vars[name]
		c.expr(n.Right.Expr, r)
		if dest != r {
			c.emit(MOVE, dest, r, 0)
		}
	default:
		panic(fmt.Sprintf("unhandled expression %T", e))
	}
}

// operand returns a register holding e's value, allocating scratch only when e
// isn't already a variable.
func (c *Compiler) operand(e ast.Expr) int {
	if id, ok := e.(*ast.Identifier); ok {
		if r, ok := c.vars[id.Name]; ok {
			return r
		}
	}
	r := c.alloc()
	c.expr(e, r)
	return r
}

// binop maps a source operator to the matching opcode.
func binop(t token.Token) int {
	switch t {
	case token.Plus:
		return ADD
	case token.Minus:
		return SUB
	case token.Multiply:
		return MUL
	case token.LessOrEqual:
		return LE
	case token.Less:
		return LT
	}
	panic("unsupported operator: " + t.String())
}

func isConsoleLog(e ast.Expr) bool {
	m, ok := e.(*ast.MemberExpression)
	if !ok {
		return false
	}
	obj, ok := m.Object.Expr.(*ast.Identifier)
	if !ok || obj.Name != "console" {
		return false
	}
	id, ok := m.Property.Prop.(*ast.Identifier)
	return ok && id.Name == "log"
}

// Binary serialization. Layout (big-endian):
//
//	nConsts : uint8
//	consts  : nConsts × float64
//	nInstrs : uint16
//	instrs  : nInstrs × { op:uint8, A:uint16, B:uint16, C:uint16 }
func (c *Compiler) serialize() []byte {
	buf := new(bytes.Buffer)
	buf.WriteByte(byte(len(c.consts)))
	for _, k := range c.consts {
		binary.Write(buf, binary.BigEndian, k)
	}
	binary.Write(buf, binary.BigEndian, uint16(len(c.code)))
	for _, in := range c.code {
		buf.WriteByte(byte(in.Op))
		binary.Write(buf, binary.BigEndian, uint16(in.A))
		binary.Write(buf, binary.BigEndian, uint16(in.B))
		binary.Write(buf, binary.BigEndian, uint16(in.C))
	}
	return buf.Bytes()
}

func xorCipher(data, key []byte) []byte {
	out := make([]byte, len(data))
	for i := range data {
		out[i] = data[i] ^ key[i%len(key)]
	}
	return out
}

// Emit the self-contained JS interpreter.
const vmTemplate = `  // 1. base64 decode, then XOR-decrypt
  var raw = atob(B), bytes = new Uint8Array(raw.length);
  for (var n = 0; n < raw.length; n++) bytes[n] = raw.charCodeAt(n) ^ KEY[n % KEY.length];

  // 2. parse the binary blob into constants K and program P
  var dv = new DataView(bytes.buffer), off = 0;
  var K = [], nc = bytes[off++];
  for (var n = 0; n < nc; n++) { K.push(dv.getFloat64(off)); off += 8; }
  var P = [], ni = dv.getUint16(off); off += 2;
  for (var n = 0; n < ni; n++) {
    P.push([bytes[off], dv.getUint16(off + 1), dv.getUint16(off + 3), dv.getUint16(off + 5)]);
    off += 7;
  }

  // 3. one handler function per opcode, indexed by opcode number
  var R = [], pc = 0;
  var H = [
    function (i) { R[i[1]] = K[i[2]]; },                    // 0  LOADK
    function (i) { R[i[1]] = R[i[2]]; },                    // 1  MOVE
    function (i) { R[i[1]] = R[i[2]] + R[i[3]]; },          // 2  ADD
    function (i) { R[i[1]] = R[i[2]] - R[i[3]]; },          // 3  SUB
    function (i) { R[i[1]] = R[i[2]] * R[i[3]]; },          // 4  MUL
    function (i) { R[i[1]] = R[i[2]] <= R[i[3]] ? 1 : 0; }, // 5  LE
    function (i) { R[i[1]] = R[i[2]] <  R[i[3]] ? 1 : 0; }, // 6  LT
    function (i) { pc = i[1]; },                            // 7  JMP
    function (i) { if (!R[i[1]]) pc = i[2]; },              // 8  JMPF
    function (i) { console.log(R[i[1]]); },                 // 9  PRINT
    function (i) { pc = P.length; }                         // 10 HALT
  ];

  // 4. fetch-decode-dispatch
  while (pc < P.length) { var i = P[pc++]; H[i[0]](i); }`

func (c *Compiler) emitJS() string {
	b64 := base64.StdEncoding.EncodeToString(xorCipher(c.serialize(), xorKey))
	keyParts := make([]string, len(xorKey))
	for i, k := range xorKey {
		keyParts[i] = strconv.Itoa(int(k))
	}
	var sb strings.Builder
	sb.WriteString("(function () {\n")
	sb.WriteString("  var B = \"" + b64 + "\";\n")
	sb.WriteString("  var KEY = [" + strings.Join(keyParts, ", ") + "];\n")
	sb.WriteString(vmTemplate)
	sb.WriteString("\n})();\n")
	return sb.String()
}

func main() {
	src := `let total = 0;
let i = 1;
while (i <= 5) {
  total = total + i;
  i = i + 1;
}
console.log(total);`

	prog, err := parser.ParseFile(src)
	if err != nil {
		panic(err)
	}

	c := &Compiler{vars: map[string]int{}}
	for _, st := range prog.Body {
		c.stmt(st.Stmt)
	}
	c.emit(HALT, 0, 0, 0)

	os.WriteFile("out.js", []byte(c.emitJS()), 0644)
}
