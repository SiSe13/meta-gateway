package runtimeconfig

// ValidationError 标记客户端输入校验失败（应返回 400），错误文本保持原样供前端展示。
// 处理函数用 errors.As 判断，避免依赖错误文案中的关键词。
type ValidationError struct {
	Err error
}

func (e *ValidationError) Error() string { return e.Err.Error() }

func (e *ValidationError) Unwrap() error { return e.Err }
