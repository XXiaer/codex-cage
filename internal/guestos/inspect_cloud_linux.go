//go:build cage_cloud

package guestos

import "context"

// The cloud kit runs containers even on hosts without a hypervisor.
func Inspect(context.Context) Inspection {
	return Inspection{WorkbenchSupport: "unsupported-host", Detail: "云端容器服务不使用本机虚拟化。"}
}
