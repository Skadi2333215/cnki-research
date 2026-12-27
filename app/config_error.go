package main

// configError 表示配置有问题（密钥、地址、模型），重试没有用，需要用户处理。
type configError struct{ msg string }

func (e configError) Error() string { return e.msg }
