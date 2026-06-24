# Writing a JavaScript VM in Go - Part 1

Companion code for the disasm.dev article **[Writing a JavaScript VM in Go](https://disasm.dev/blog/writing-a-javascript-vm-in-go/)**.

A minimal **register-based** JavaScript VM compiler in ~300 lines of Go. It:

1. parses a small JS subset with [go-fast](https://github.com/T14Raptor/go-fAST),
2. compiles it to Lua-style register bytecode (`iABC` layout),
3. serializes that to a compact binary blob,
4. XOR-encrypts and base64-encodes it,
5. and emits a self-contained JS interpreter (handler-table dispatch) that runs it.

It tracks go-fast's **tagged-union** AST: `ast.Expression` / `ast.Statement` are
value-type discriminated unions rather than boxed interfaces, so the compiler
switches on `.Kind()` and pulls the concrete node out with a typed accessor
(`s.MustWhile()`, `e.Identifier()`, ...). `go.mod` already pins the right version.

It's a teaching example of how VM-based obfuscation works, the kind now shipped by
anti-bot vendors like DataDome and Incapsula. It is intentionally simple: no IR, no
optimizations, no closures/objects/strings. Part 1 of a series.

## Run it

```sh
go run .      # virtualizes the embedded sample program, writes out.js
node out.js   # prints 15
```

## The program it virtualizes

The sample is embedded in `main.go`:

```js
let total = 0;
let i = 1;
while (i <= 5) {
  total = total + i;
  i = i + 1;
}
console.log(total);
```

`go run .` turns that into `out.js`: an opaque base64 blob plus a tiny interpreter.
Nothing JavaScript-shaped survives: no `while`, no `<=`, no variable names, just
registers and integers.

## How it fits together

```
JavaScript source
     │  parse with go-fast
     ▼
register bytecode
     │  serialise, XOR, base64
     ▼
out.js  (blob + interpreter)
```

The full walkthrough (instruction set, register allocation, back-patching, the
binary format and the interpreter) is in the
[article](https://disasm.dev/blog/writing-a-javascript-vm-in-go/).

## License

MIT. See [LICENSE](LICENSE).
