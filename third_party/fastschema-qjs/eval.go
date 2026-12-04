package qjs

import "errors"

// ErrOutOfMemory indicates an allocation failure reported by the engine.
var ErrOutOfMemory = errors.New("quickjs out of memory")

func load(c *Context, file string, flags ...EvalOptionFunc) (*Value, error) {
	if file == "" {
		return nil, ErrInvalidFileName
	}

	// Module: Force TypeModule() since load only works with modules
	flags = append(flags, TypeModule())
	option := createEvalOption(c, file, flags...)

	evalOptions := option.Handle()

	defer option.Free()

	c.TakeOutOfMemory() // Reset the previous operation before entering the engine.
	result := c.Call("QJS_Load", c.Raw(), evalOptions)

	return normalizeJsValue(c, result)
}

func eval(c *Context, file string, flags ...EvalOptionFunc) (*Value, error) {
	if file == "" {
		return nil, ErrInvalidFileName
	}

	option := createEvalOption(c, file, flags...)

	evalOptions := option.Handle()
	defer option.Free()

	c.TakeOutOfMemory() // Reset the previous operation before entering the engine.
	result := c.Call("QJS_Eval", c.Raw(), evalOptions)

	return normalizeJsValue(c, result)
}

func compile(c *Context, file string, flags ...EvalOptionFunc) (_ []byte, err error) {
	option := createEvalOption(c, file, flags...)

	evalOptions := option.Handle()
	defer option.Free()

	c.TakeOutOfMemory() // Reset the previous operation before entering the engine.
	result := c.Call("QJS_Compile2", c.Raw(), evalOptions)
	if result, err = normalizeJsValue(c, result); err != nil {
		return nil, err
	}

	defer result.Free()

	bytecodeBytes := result.Bytes()

	// Bytecode: Create independent copy to avoid memory corruption
	bytes := make([]byte, len(bytecodeBytes))
	copy(bytes, bytecodeBytes)

	return bytes, nil
}

func normalizeJsValue(c *Context, value *Value) (*Value, error) {
	// Read the flag before exception formatting can allocate or fail.
	oom := c.TakeOutOfMemory()
	hasException := c.HasException()
	if hasException {
		value.Free()
		if oom {
			v := c.Call("JS_GetException", c.Raw())
			v.Free()
			return nil, ErrOutOfMemory
		}

		return nil, c.Exception()
	}

	if value.IsError() {
		defer value.Free()
		if oom {
			return nil, ErrOutOfMemory
		}

		return nil, value.Exception()
	}

	return value, nil
}
