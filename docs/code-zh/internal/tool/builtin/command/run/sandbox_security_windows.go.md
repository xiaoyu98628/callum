```go
package 运行

import (
	二进制包 "encoding/binary"
	错误判断包 "errors"
	格式化包 "fmt"
	操作系统包 "os"
	运行时包 "runtime"
	不安全操作包 "unsafe"

	Windows包 "golang.org/x/sys/windows"

	工具包 "github.com/xiaoyu98628/callum/internal/tool"
)

const 沙箱文件全部访问 = 0x001f01ff
const 沙箱删除子级 = 0x40

var (
	沙箱用户环境            = Windows包.新建延迟系统动态链接库("userenv.dll")
	创建应用容器配置档 = 沙箱用户环境.新建进程("CreateAppContainerProfile")
	删除应用容器配置档 = 沙箱用户环境.新建进程("DeleteAppContainerProfile")
	派生应用容器SID     = 沙箱用户环境.新建进程("DeriveAppContainerSidFromAppContainerName")
	创建受限词元     = Windows包.新建延迟系统动态链接库("advapi32.dll").新建进程("CreateRestrictedToken")
)

// securityCapabilities 使用 Windows SDK 布局，适用于 x64 和 ARM64。
type 安全能力集 struct {
	SID          *Windows包.SID
	能力集 *Windows包.SID并且属性集
	数量        uint32
	预留     uint32
}

func 沙箱结果码(结果 uintptr) error {
	if int32(结果) >= 0 {
		return nil
	}
	if uint32(结果)>>16&0x1fff == 7 {
		return Windows包.系统错误码(uint32(结果) & 0xffff)
	}
	return 格式化包.格式化创建错误("Windows 沙箱 API 返回 HRESULT 0x%08x", uint32(结果))
}

func 沙箱SID(名称 string) (*Windows包.SID, error) {
	宽字符, 错误 := Windows包.UTF16指针来源字符串(名称)
	if 错误 != nil {
		return nil, 错误
	}
	var SID *Windows包.SID
	结果, _, _ := 派生应用容器SID.调用(uintptr(不安全操作包.指针(宽字符)), uintptr(不安全操作包.指针(&SID)))
	if 错误 := 沙箱结果码(结果); 错误 != nil {
		return nil, 错误
	}
	copy, 复制错误 := SID.复制()
	return copy, 错误判断包.合并(复制错误, Windows包.释放SID(SID))
}

func 新建沙箱配置档(名称 string, 预期 *Windows包.SID) (bool, error) {
	宽字符, 错误 := Windows包.UTF16指针来源字符串(名称)
	if 错误 != nil {
		return false, 错误
	}
	var SID *Windows包.SID
	结果, _, _ := 创建应用容器配置档.调用(uintptr(不安全操作包.指针(宽字符)), uintptr(不安全操作包.指针(宽字符)), uintptr(不安全操作包.指针(宽字符)), 0, 0, uintptr(不安全操作包.指针(&SID)))
	if 错误 := 沙箱结果码(结果); 错误 != nil {
		return false, 错误
	}
	var 身份错误 error
	if !SID.等于(预期) {
		身份错误 = 工具包.已拒绝错误
	}
	return true, 错误判断包.合并(身份错误, Windows包.释放SID(SID))
}

func 移除沙箱配置档(名称 string) error {
	宽字符, 错误 := Windows包.UTF16指针来源字符串(名称)
	if 错误 != nil {
		return 错误
	}
	结果, _, _ := 删除应用容器配置档.调用(uintptr(不安全操作包.指针(宽字符)))
	错误 = 沙箱结果码(结果)
	if 错误判断包.是否属于(错误, Windows包.错误文件不已找到) || 错误判断包.是否属于(错误, Windows包.错误路径不已找到) || 错误判断包.是否属于(错误, Windows包.错误不已找到) {
		return nil
	}
	return 错误
}

func 沙箱受限词元(SID *Windows包.SID) (Windows包.词元, error) {
	var 原始, 受限 Windows包.词元
	if 错误 := Windows包.打开进程词元(Windows包.当前进程(), Windows包.词元重复|Windows包.词元查询|Windows包.词元分配主要|Windows包.词元调整默认属性, &原始); 错误 != nil {
		return 0, 错误
	}
	// 仅禁用额外特权；目录和网络权限由每次独立 AppContainer 的包身份约束。
	// 不叠加 WRITE_RESTRICTED，避免 NUL 和运行时同步对象的初始化失败。
	结果, _, 调用错误 := 创建受限词元.调用(uintptr(原始), 0x1, 0, 0, 0, 0, 0, 0, uintptr(不安全操作包.指针(&受限)))
	错误 := 原始.关闭()
	if 结果 == 0 {
		return 0, 错误判断包.合并(调用错误, 错误)
	}
	if 错误 != nil {
		return 0, 错误判断包.合并(错误, 受限.关闭())
	}
	用户, 错误 := Windows包.获取当前进程词元().获取词元用户()
	if 错误 != nil {
		return 0, 错误判断包.合并(错误, 受限.关闭())
	}
	// 子进程创建的进程、线程和同步对象也必须允许本次包身份访问。
	// 仅在令牌默认 DACL 中授权，不扩大任何文件目录的授权范围。
	安全描述符, 错误 := Windows包.安全描述符来源字符串("D:P(A;;GA;;;SY)(A;;GA;;;" + 用户.用户.SID.字符串() + ")(A;;GA;;;" + SID.字符串() + ")")
	if 错误 != nil {
		return 0, 错误判断包.合并(错误, 受限.关闭())
	}
	ACL, _, 错误 := 安全描述符.DACL()
	if 错误 != nil {
		return 0, 错误判断包.合并(错误, 受限.关闭())
	}
	默认DACL := struct{ ACL *Windows包.ACL }{ACL}
	错误 = Windows包.设置词元信息(受限, Windows包.词元默认DACL, (*byte)(不安全操作包.指针(&默认DACL)), uint32(不安全操作包.大小(默认DACL)))
	运行时包.保留存活(安全描述符)
	if 错误 != nil {
		return 0, 错误判断包.合并(错误, 受限.关闭())
	}
	return 受限, nil
}

func 核验沙箱进程(进程 Windows包.句柄, 预期 *Windows包.SID) (返回错误 error) {
	var 词元 Windows包.词元
	if 错误 := Windows包.打开进程词元(进程, Windows包.词元查询, &词元); 错误 != nil {
		return 错误
	}
	defer func() { 返回错误 = 错误判断包.合并(返回错误, 词元.关闭()) }()
	var 应用容器, 已返回 uint32
	// TOKEN_INFORMATION_CLASS 的 TokenIsAppContainer 与 TokenAppContainerSid 分别为 29、31。
	if 错误 := Windows包.获取词元信息(词元, 29, (*byte)(不安全操作包.指针(&应用容器)), 4, &已返回); 错误 != nil {
		return 错误
	}
	if 应用容器 != 1 {
		return 工具包.已拒绝错误
	}
	错误 := Windows包.获取词元信息(词元, 31, nil, 0, &已返回)
	if !错误判断包.是否属于(错误, Windows包.错误不足缓冲区) || 已返回 < uint32(不安全操作包.大小(uintptr(0))) || 已返回 > 65536 {
		return 错误判断包.合并(工具包.已拒绝错误, 错误)
	}
	缓冲区 := make([]byte, 已返回)
	if 错误 := Windows包.获取词元信息(词元, 31, &缓冲区[0], uint32(len(缓冲区)), &已返回); 错误 != nil {
		return 错误
	}
	SID := *(**Windows包.SID)(不安全操作包.指针(&缓冲区[0]))
	if SID == nil || !SID.等于(预期) {
		return 工具包.已拒绝错误
	}
	运行时包.保留存活(缓冲区)
	return nil
}

func 打开沙箱ACL路径(路径 string) (*操作系统包.文件, error) {
	宽字符, 错误 := Windows包.UTF16指针来源字符串(路径)
	if 错误 != nil {
		return nil, 错误
	}
	// 仅请求安全描述符权限，避免 DELETE 与 os.Root 等持有者的共享模式冲突。
	访问 := uint32(Windows包.读取控制 | Windows包.写入自主访问控制)
	句柄, 错误 := Windows包.创建文件(宽字符, 访问, Windows包.文件共享读取|Windows包.文件共享写入|Windows包.文件共享删除, nil, Windows包.打开已有, Windows包.文件命令行参数备份语义|Windows包.文件命令行参数打开重解析点, 0)
	if 错误 != nil {
		return nil, 错误
	}
	return 操作系统包.新建文件(uintptr(句柄), 路径), nil
}

func 沙箱路径身份(路径 string) (身份 string, 返回错误 error) {
	文件, 错误 := 打开目标路径(路径)
	if 错误 != nil {
		return "", 错误
	}
	defer func() { 返回错误 = 错误判断包.合并(返回错误, 文件.关闭()) }()
	var 信息 Windows包.依据句柄文件信息
	if 错误 := Windows包.获取文件信息依据句柄(Windows包.句柄(文件.文件描述符()), &信息); 错误 != nil {
		return "", 错误
	}
	if 信息.文件属性集&Windows包.文件属性重解析点 != 0 {
		return "", 工具包.已拒绝错误
	}
	return Windows文件身份(信息), nil
}

func 更新沙箱ACL(条目 沙箱ACL条目, SID *Windows包.SID, 移除 bool) (返回错误 error) {
	return 带访问记录更新沙箱ACL(条目, SID, 移除, nil)
}

// 回收记录按卷、文件标识和创建时间去重，避免路径替换或文件标识复用命中旧结果。
func 带访问记录更新沙箱ACL(条目 沙箱ACL条目, SID *Windows包.SID, 移除 bool, 已访问 map[string]struct{}) (返回错误 error) {
	文件, 错误 := 打开沙箱ACL路径(条目.路径)
	if 移除 && (错误判断包.是否属于(错误, Windows包.错误文件不已找到) || 错误判断包.是否属于(错误, Windows包.错误路径不已找到)) {
		return nil
	}
	if 错误 != nil {
		return 错误
	}
	var 访问键 string
	defer func() {
		返回错误 = 错误判断包.合并(返回错误, 文件.关闭())
		if 返回错误 == nil && 移除 && 已访问 != nil {
			已访问[访问键] = struct{}{}
		}
	}()
	var 信息 Windows包.依据句柄文件信息
	if 错误 := Windows包.获取文件信息依据句柄(Windows包.句柄(文件.文件描述符()), &信息); 错误 != nil {
		return 错误
	}
	if !移除 && 信息.文件属性集&Windows包.文件属性重解析点 != 0 {
		return 工具包.冲突错误
	}
	目录 := 信息.文件属性集&Windows包.文件属性目录 != 0
	if !移除 && 目录 != 条目.目录 {
		return 工具包.冲突错误
	}
	// 属性与身份来自同一次句柄查询，不为身份再发起系统调用。
	身份 := Windows文件身份(信息)
	if !移除 && 条目.身份 != "" && 身份 != 条目.身份 {
		return 工具包.冲突错误
	}
	if 移除 && 已访问 != nil {
		访问键 = 格式化包.格式化字符串("%s:%d:%d", 身份, 信息.创建时间.时间高位, 信息.创建时间.时间低位)
		if _, 成功 := 已访问[访问键]; 成功 {
			return nil
		}
		if len(已访问) >= 最大沙箱条目集 {
			return &工具包.资源上限错误{资源名称: "Windows 沙箱 ACL 回收对象数", 实际值: len(已访问) + 1, 上限: 最大沙箱条目集}
		}
	}
	安全描述符, 错误 := Windows包.获取安全信息(Windows包.句柄(文件.文件描述符()), Windows包.步骤错误文件对象, Windows包.DACL安全信息)
	if 错误 != nil {
		return 错误
	}
	ACL, _, 错误 := 安全描述符.DACL()
	if 错误 != nil {
		return 错误
	}
	if ACL == nil {
		if 移除 {
			return nil
		}
		return 工具包.已拒绝错误
	}
	已更新, 已变更, 错误 := 变更沙箱ACL(ACL, 条目, SID, 移除)
	if 错误 != nil || !已变更 {
		return 错误
	}
	// NtSetSecurityObject 只更新已固定的对象，不像 SetSecurityInfo 自动遍历
	// 现有子项；因此既不需要 DELETE 权限，也不会触碰未复核的链接目标。
	绝对安全描述符, 错误 := 安全描述符.转为绝对安全描述符()
	if 错误 != nil {
		return 错误
	}
	控制标记, _, 错误 := 安全描述符.控制()
	if 错误 != nil {
		return 错误
	}
	_, 采用默认值, 错误 := 安全描述符.DACL()
	if 错误 != nil {
		return 错误
	}
	if 错误 := 绝对安全描述符.设置DACL(已更新, true, 采用默认值); 错误 != nil {
		return 错误
	}
	// SetDACL 会重置继承标记；只调整本次 SID，不改变原有继承策略。
	const 继承控制掩码 = Windows包.DACL已自动继承 | Windows包.DACL自动继承请求 | Windows包.DACL受保护
	继承标记 := 控制标记 & 继承控制掩码
	if 继承标记&Windows包.DACL已自动继承 != 0 {
		继承标记 |= Windows包.DACL自动继承请求
	}
	if 错误 := 绝对安全描述符.设置控制标记(继承控制掩码, 继承标记); 错误 != nil {
		return 错误
	}
	var 固定器 运行时包.固定器
	固定器.固定(绝对安全描述符)
	固定器.固定(已更新)
	defer 固定器.解除固定()
	系统过程 := Windows包.新建延迟系统动态链接库("ntdll.dll").新建进程("NtSetSecurityObject")
	状态, _, _ := 系统过程.调用(文件.文件描述符(), uintptr(Windows包.DACL安全信息), uintptr(不安全操作包.指针(绝对安全描述符)))
	运行时包.保留存活(安全描述符)
	运行时包.保留存活(已更新)
	if int32(状态) < 0 {
		return Windows包.NT状态码(状态).系统错误码()
	}
	return nil
}

// 合并或移除当前执行的权限，保留其他执行及用户的 ACL 条目。
func 变更沙箱ACL(ACL *Windows包.ACL, 条目 沙箱ACL条目, SID *Windows包.SID, 移除 bool) (*Windows包.ACL, bool, error) {
	if 移除 {
		已筛选, 已变更, 错误 := 移除沙箱访问控制项集(ACL, SID)
		if 错误 != nil || !已变更 {
			return ACL, 已变更, 错误
		}
		return (*Windows包.ACL)(不安全操作包.指针(&已筛选[0])), true, nil
	}
	var 固定器 运行时包.固定器
	defer 固定器.解除固定()
	继承标记 := uint32(0)
	if 条目.目录 && !条目.自身仅 {
		继承标记 = Windows包.对象继承访问控制项 | Windows包.容器继承访问控制项
	}
	模式 := Windows包.访问模式(Windows包.授权访问)
	if 条目.拒绝 {
		模式 = Windows包.拒绝访问
	}
	var 条目集 []Windows包.显式访问
	固定器.固定(SID)
	受托方 := Windows包.受托方{受托方表单: Windows包.受托方是SID, 受托方类型: Windows包.受托方是未知, 受托方值: Windows包.受托方值来源SID(SID)}
	条目集 = append(条目集, Windows包.显式访问{访问权限: Windows包.访问掩码(条目.掩码), 访问模式: 模式, 继承: 继承标记, 受托方: 受托方})
	if 条目.目录 && !条目.拒绝 && 条目.掩码&Windows包.文件写入数据 != 0 {
		条目集 = append(条目集, Windows包.显式访问{访问权限: Windows包.删除, 访问模式: Windows包.授权访问, 继承: 继承标记 | Windows包.继承仅访问控制项, 受托方: 受托方})
	}
	if 条目.拒绝 && 条目.掩码 != 沙箱文件全部访问 {
		条目集 = append(条目集, Windows包.显式访问{访问权限: Windows包.文件通用读取 | Windows包.文件通用执行, 访问模式: Windows包.授权访问, 继承: 继承标记, 受托方: 受托方})
	}
	已更新, 错误 := Windows包.ACL来源条目集(条目集, ACL)
	return 已更新, 错误 == nil, 错误
}

// 已有系统安装目录可通过 All Application Packages 提供读取，不修改这些目录的 ACL。
func 环境Windows读取(路径 string) bool {
	安全描述符, 错误 := Windows包.获取命名安全信息(路径, Windows包.步骤错误文件对象, Windows包.DACL安全信息)
	if 错误 != nil {
		return false
	}
	ACL, _, 错误 := 安全描述符.DACL()
	if 错误 != nil || ACL == nil {
		return false
	}
	SID, 错误 := Windows包.字符串目标SID("S-1-15-2-1")
	if 错误 != nil {
		return false
	}
	var 固定器 运行时包.固定器
	固定器.固定(SID)
	defer 固定器.解除固定()
	受托方 := Windows包.受托方{受托方表单: Windows包.受托方是SID, 受托方类型: Windows包.受托方是正确已知组, 受托方值: Windows包.受托方值来源SID(SID)}
	var 掩码 uint32
	系统过程 := Windows包.新建延迟系统动态链接库("advapi32.dll").新建进程("GetEffectiveRightsFromAclW")
	结果, _, _ := 系统过程.调用(uintptr(不安全操作包.指针(ACL)), uintptr(不安全操作包.指针(&受托方)), uintptr(不安全操作包.指针(&掩码)))
	运行时包.保留存活(安全描述符)
	if 结果 != 0 {
		return false
	}
	预期 := uint32(Windows包.文件通用读取 | Windows包.文件通用执行)
	return 掩码&预期 == 预期 || 掩码&Windows包.通用全部 != 0
}

// 回收只移除本次 SID 的 ACE，保留其他执行及用户在运行期间新增的权限。
func 移除沙箱访问控制项集(ACL *Windows包.ACL, SID *Windows包.SID) ([]byte, bool, error) {
	头部 := 不安全操作包.切片((*byte)(不安全操作包.指针(ACL)), 8)
	大小 := int(二进制包.小端字节序.无符号整数16(头部[2:4]))
	if 大小 < 8 {
		return nil, false, 工具包.无效错误
	}
	结果 := append([]byte(nil), 头部...)
	var 数量 uint16
	已变更 := false
	for 索引 := uint32(0); 索引 < uint32(ACL.访问控制项数量); 索引++ {
		var 访问控制项 *Windows包.访问允许访问控制项
		if 错误 := Windows包.获取访问控制项(ACL, 索引, &访问控制项); 错误 != nil {
			return nil, false, 错误
		}
		if 访问控制项.头部.访问控制项大小 < 4 || int(访问控制项.头部.访问控制项大小) > 大小 {
			return nil, false, 工具包.无效错误
		}
		if (访问控制项.头部.访问控制项类型 == Windows包.访问允许访问控制项类型 || 访问控制项.头部.访问控制项类型 == Windows包.访问已拒绝访问控制项类型) && 访问控制项.头部.访问控制项大小 >= 16 {
			访问控制项SID := (*Windows包.SID)(不安全操作包.指针(&访问控制项.SID开始))
			if 访问控制项SID.是否有效() && 访问控制项SID.等于(SID) {
				已变更 = true
				continue
			}
		}
		结果 = append(结果, 不安全操作包.切片((*byte)(不安全操作包.指针(访问控制项)), int(访问控制项.头部.访问控制项大小))...)
		数量++
	}
	二进制包.小端字节序.放入无符号整数16(结果[2:4], uint16(len(结果)))
	二进制包.小端字节序.放入无符号整数16(结果[4:6], 数量)
	return 结果, 已变更, nil
}
```
