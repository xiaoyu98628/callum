package run

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/xiaoyu98628/callum/internal/tool"
)

const sandboxFileAllAccess = 0x001f01ff
const sandboxDeleteChild = 0x40

var (
	sandboxUserenv            = windows.NewLazySystemDLL("userenv.dll")
	createAppContainerProfile = sandboxUserenv.NewProc("CreateAppContainerProfile")
	deleteAppContainerProfile = sandboxUserenv.NewProc("DeleteAppContainerProfile")
	deriveAppContainerSID     = sandboxUserenv.NewProc("DeriveAppContainerSidFromAppContainerName")
	createRestrictedToken     = windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")
)

// securityCapabilities 使用 Windows SDK 布局，适用于 x64 和 ARM64。
type securityCapabilities struct {
	SID          *windows.SID
	Capabilities *windows.SIDAndAttributes
	Count        uint32
	Reserved     uint32
}

func sandboxHRESULT(result uintptr) error {
	if int32(result) >= 0 {
		return nil
	}
	if uint32(result)>>16&0x1fff == 7 {
		return windows.Errno(uint32(result) & 0xffff)
	}
	return fmt.Errorf("Windows 沙箱 API 返回 HRESULT 0x%08x", uint32(result))
}

func sandboxSID(name string) (*windows.SID, error) {
	wide, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	var sid *windows.SID
	result, _, _ := deriveAppContainerSID.Call(uintptr(unsafe.Pointer(wide)), uintptr(unsafe.Pointer(&sid)))
	if err := sandboxHRESULT(result); err != nil {
		return nil, err
	}
	copy, copyErr := sid.Copy()
	return copy, errors.Join(copyErr, windows.FreeSid(sid))
}

func newSandboxProfile(name string, expected *windows.SID) (bool, error) {
	wide, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return false, err
	}
	var sid *windows.SID
	result, _, _ := createAppContainerProfile.Call(uintptr(unsafe.Pointer(wide)), uintptr(unsafe.Pointer(wide)), uintptr(unsafe.Pointer(wide)), 0, 0, uintptr(unsafe.Pointer(&sid)))
	if err := sandboxHRESULT(result); err != nil {
		return false, err
	}
	var identityErr error
	if !sid.Equals(expected) {
		identityErr = tool.ErrDenied
	}
	return true, errors.Join(identityErr, windows.FreeSid(sid))
}

func removeSandboxProfile(name string) error {
	wide, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	result, _, _ := deleteAppContainerProfile.Call(uintptr(unsafe.Pointer(wide)))
	err = sandboxHRESULT(result)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) || errors.Is(err, windows.ERROR_NOT_FOUND) {
		return nil
	}
	return err
}

func sandboxRestrictedToken(sid *windows.SID) (windows.Token, error) {
	var original, restricted windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_ADJUST_DEFAULT, &original); err != nil {
		return 0, err
	}
	// 仅禁用额外特权；目录和网络权限由每次独立 AppContainer 的包身份约束。
	// 不叠加 WRITE_RESTRICTED，避免 NUL 和运行时同步对象的初始化失败。
	result, _, callErr := createRestrictedToken.Call(uintptr(original), 0x1, 0, 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(&restricted)))
	err := original.Close()
	if result == 0 {
		return 0, errors.Join(callErr, err)
	}
	if err != nil {
		return 0, errors.Join(err, restricted.Close())
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return 0, errors.Join(err, restricted.Close())
	}
	// 子进程创建的进程、线程和同步对象也必须允许本次包身份访问。
	// 仅在令牌默认 DACL 中授权，不扩大任何文件目录的授权范围。
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;SY)(A;;GA;;;" + user.User.Sid.String() + ")(A;;GA;;;" + sid.String() + ")")
	if err != nil {
		return 0, errors.Join(err, restricted.Close())
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return 0, errors.Join(err, restricted.Close())
	}
	defaultDACL := struct{ ACL *windows.ACL }{acl}
	err = windows.SetTokenInformation(restricted, windows.TokenDefaultDacl, (*byte)(unsafe.Pointer(&defaultDACL)), uint32(unsafe.Sizeof(defaultDACL)))
	runtime.KeepAlive(sd)
	if err != nil {
		return 0, errors.Join(err, restricted.Close())
	}
	return restricted, nil
}

func verifySandboxProcess(process windows.Handle, expected *windows.SID) (retErr error) {
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, token.Close()) }()
	var appContainer, returned uint32
	// TOKEN_INFORMATION_CLASS 的 TokenIsAppContainer 与 TokenAppContainerSid 分别为 29、31。
	if err := windows.GetTokenInformation(token, 29, (*byte)(unsafe.Pointer(&appContainer)), 4, &returned); err != nil {
		return err
	}
	if appContainer != 1 {
		return tool.ErrDenied
	}
	err := windows.GetTokenInformation(token, 31, nil, 0, &returned)
	if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) || returned < uint32(unsafe.Sizeof(uintptr(0))) || returned > 65536 {
		return errors.Join(tool.ErrDenied, err)
	}
	buffer := make([]byte, returned)
	if err := windows.GetTokenInformation(token, 31, &buffer[0], uint32(len(buffer)), &returned); err != nil {
		return err
	}
	sid := *(**windows.SID)(unsafe.Pointer(&buffer[0]))
	if sid == nil || !sid.Equals(expected) {
		return tool.ErrDenied
	}
	runtime.KeepAlive(buffer)
	return nil
}

func openSandboxACLPath(path string) (*os.File, error) {
	wide, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	// 仅请求安全描述符权限，避免 DELETE 与 os.Root 等持有者的共享模式冲突。
	access := uint32(windows.READ_CONTROL | windows.WRITE_DAC)
	handle, err := windows.CreateFile(wide, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

func sandboxPathIdentity(path string) (identity string, retErr error) {
	file, err := openTargetPath(path)
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, file.Close()) }()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info); err != nil {
		return "", err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return "", tool.ErrDenied
	}
	return windowsFileIdentity(info), nil
}

func updateSandboxACL(entry sandboxACLEntry, sid *windows.SID, remove bool) (retErr error) {
	return updateSandboxACLWithVisits(entry, sid, remove, nil)
}

// 回收记录按卷、文件标识和创建时间去重，避免路径替换或文件标识复用命中旧结果。
func updateSandboxACLWithVisits(entry sandboxACLEntry, sid *windows.SID, remove bool, visited map[string]struct{}) (retErr error) {
	file, err := openSandboxACLPath(entry.Path)
	if remove && (errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND)) {
		return nil
	}
	if err != nil {
		return err
	}
	var visitKey string
	defer func() {
		retErr = errors.Join(retErr, file.Close())
		if retErr == nil && remove && visited != nil {
			visited[visitKey] = struct{}{}
		}
	}()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info); err != nil {
		return err
	}
	if !remove && info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return tool.ErrConflict
	}
	directory := info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	if !remove && directory != entry.Directory {
		return tool.ErrConflict
	}
	// 属性与身份来自同一次句柄查询，不为身份再发起系统调用。
	identity := windowsFileIdentity(info)
	if !remove && entry.Identity != "" && identity != entry.Identity {
		return tool.ErrConflict
	}
	if remove && visited != nil {
		visitKey = fmt.Sprintf("%s:%d:%d", identity, info.CreationTime.HighDateTime, info.CreationTime.LowDateTime)
		if _, ok := visited[visitKey]; ok {
			return nil
		}
		if len(visited) >= maxSandboxEntries {
			return &tool.ResourceLimitError{Resource: "Windows 沙箱 ACL 回收对象数", Actual: len(visited) + 1, Limit: maxSandboxEntries}
		}
	}
	sd, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if acl == nil {
		if remove {
			return nil
		}
		return tool.ErrDenied
	}
	updated, changed, err := changeSandboxACL(acl, entry, sid, remove)
	if err != nil || !changed {
		return err
	}
	// NtSetSecurityObject 只更新已固定的对象，不像 SetSecurityInfo 自动遍历
	// 现有子项；因此既不需要 DELETE 权限，也不会触碰未复核的链接目标。
	absolute, err := sd.ToAbsolute()
	if err != nil {
		return err
	}
	control, _, err := sd.Control()
	if err != nil {
		return err
	}
	_, defaulted, err := sd.DACL()
	if err != nil {
		return err
	}
	if err := absolute.SetDACL(updated, true, defaulted); err != nil {
		return err
	}
	// SetDACL 会重置继承标记；只调整本次 SID，不改变原有继承策略。
	const inherited = windows.SE_DACL_AUTO_INHERITED | windows.SE_DACL_AUTO_INHERIT_REQ | windows.SE_DACL_PROTECTED
	inheritance := control & inherited
	if inheritance&windows.SE_DACL_AUTO_INHERITED != 0 {
		inheritance |= windows.SE_DACL_AUTO_INHERIT_REQ
	}
	if err := absolute.SetControl(inherited, inheritance); err != nil {
		return err
	}
	var pinned runtime.Pinner
	pinned.Pin(absolute)
	pinned.Pin(updated)
	defer pinned.Unpin()
	proc := windows.NewLazySystemDLL("ntdll.dll").NewProc("NtSetSecurityObject")
	status, _, _ := proc.Call(file.Fd(), uintptr(windows.DACL_SECURITY_INFORMATION), uintptr(unsafe.Pointer(absolute)))
	runtime.KeepAlive(sd)
	runtime.KeepAlive(updated)
	if int32(status) < 0 {
		return windows.NTStatus(status).Errno()
	}
	return nil
}

// 合并或移除当前执行的权限，保留其他执行及用户的 ACL 条目。
func changeSandboxACL(acl *windows.ACL, entry sandboxACLEntry, sid *windows.SID, remove bool) (*windows.ACL, bool, error) {
	if remove {
		filtered, changed, err := removeSandboxACEs(acl, sid)
		if err != nil || !changed {
			return acl, changed, err
		}
		return (*windows.ACL)(unsafe.Pointer(&filtered[0])), true, nil
	}
	var pinned runtime.Pinner
	defer pinned.Unpin()
	inheritance := uint32(0)
	if entry.Directory && !entry.SelfOnly {
		inheritance = windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE
	}
	mode := windows.ACCESS_MODE(windows.GRANT_ACCESS)
	if entry.Deny {
		mode = windows.DENY_ACCESS
	}
	var entries []windows.EXPLICIT_ACCESS
	pinned.Pin(sid)
	trustee := windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_UNKNOWN, TrusteeValue: windows.TrusteeValueFromSID(sid)}
	entries = append(entries, windows.EXPLICIT_ACCESS{AccessPermissions: windows.ACCESS_MASK(entry.Mask), AccessMode: mode, Inheritance: inheritance, Trustee: trustee})
	if entry.Directory && !entry.Deny && entry.Mask&windows.FILE_WRITE_DATA != 0 {
		entries = append(entries, windows.EXPLICIT_ACCESS{AccessPermissions: windows.DELETE, AccessMode: windows.GRANT_ACCESS, Inheritance: inheritance | windows.INHERIT_ONLY_ACE, Trustee: trustee})
	}
	if entry.Deny && entry.Mask != sandboxFileAllAccess {
		entries = append(entries, windows.EXPLICIT_ACCESS{AccessPermissions: windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE, AccessMode: windows.GRANT_ACCESS, Inheritance: inheritance, Trustee: trustee})
	}
	updated, err := windows.ACLFromEntries(entries, acl)
	return updated, err == nil, err
}

// 已有系统安装目录可通过 All Application Packages 提供读取，不修改这些目录的 ACL。
func ambientWindowsRead(path string) bool {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false
	}
	sid, err := windows.StringToSid("S-1-15-2-1")
	if err != nil {
		return false
	}
	var pinned runtime.Pinner
	pinned.Pin(sid)
	defer pinned.Unpin()
	trustee := windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_WELL_KNOWN_GROUP, TrusteeValue: windows.TrusteeValueFromSID(sid)}
	var mask uint32
	proc := windows.NewLazySystemDLL("advapi32.dll").NewProc("GetEffectiveRightsFromAclW")
	result, _, _ := proc.Call(uintptr(unsafe.Pointer(acl)), uintptr(unsafe.Pointer(&trustee)), uintptr(unsafe.Pointer(&mask)))
	runtime.KeepAlive(sd)
	if result != 0 {
		return false
	}
	want := uint32(windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE)
	return mask&want == want || mask&windows.GENERIC_ALL != 0
}

// 回收只移除本次 SID 的 ACE，保留其他执行及用户在运行期间新增的权限。
func removeSandboxACEs(acl *windows.ACL, sid *windows.SID) ([]byte, bool, error) {
	header := unsafe.Slice((*byte)(unsafe.Pointer(acl)), 8)
	size := int(binary.LittleEndian.Uint16(header[2:4]))
	if size < 8 {
		return nil, false, tool.ErrInvalid
	}
	result := append([]byte(nil), header...)
	var count uint16
	changed := false
	for index := uint32(0); index < uint32(acl.AceCount); index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, index, &ace); err != nil {
			return nil, false, err
		}
		if ace.Header.AceSize < 4 || int(ace.Header.AceSize) > size {
			return nil, false, tool.ErrInvalid
		}
		if (ace.Header.AceType == windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE) && ace.Header.AceSize >= 16 {
			aceSID := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if aceSID.IsValid() && aceSID.Equals(sid) {
				changed = true
				continue
			}
		}
		result = append(result, unsafe.Slice((*byte)(unsafe.Pointer(ace)), int(ace.Header.AceSize))...)
		count++
	}
	binary.LittleEndian.PutUint16(result[2:4], uint16(len(result)))
	binary.LittleEndian.PutUint16(result[4:6], count)
	return result, changed, nil
}
