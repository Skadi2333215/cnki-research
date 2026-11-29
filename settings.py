"""Per-user Windows credentials and desktop preferences."""
import ctypes as c
from ctypes import wintypes as w
import winreg

TARGET = "CNKIResearch/DeepSeek"
PREFS = r"Software\CNKIResearch"
MODELS = ("deepseek-flash", "deepseek-v4-pro")


class Credential(c.Structure):
    _fields_ = [
        ("Flags", w.DWORD), ("Type", w.DWORD), ("TargetName", w.LPWSTR),
        ("Comment", w.LPWSTR), ("LastWritten", w.FILETIME),
        ("CredentialBlobSize", w.DWORD), ("CredentialBlob", c.c_void_p),
        ("Persist", w.DWORD), ("AttributeCount", w.DWORD),
        ("Attributes", c.c_void_p), ("TargetAlias", w.LPWSTR), ("UserName", w.LPWSTR),
    ]


api = c.WinDLL("advapi32", use_last_error=True)


def read_key():
    ptr = c.POINTER(Credential)()
    if not api.CredReadW(TARGET, 1, 0, c.byref(ptr)):
        code = c.get_last_error()
        if code == 1168:
            return ""
        raise c.WinError(code)
    try:
        item = ptr.contents
        return c.string_at(item.CredentialBlob, item.CredentialBlobSize).decode()
    finally:
        api.CredFree(ptr)


def write_key(value):
    blob = c.create_string_buffer(value.encode())
    item = Credential(Type=1, TargetName=TARGET, UserName="DeepSeek", Persist=2,
                      CredentialBlob=c.cast(blob, c.c_void_p), CredentialBlobSize=len(blob.raw)-1)
    if not api.CredWriteW(c.byref(item), 0):
        raise c.WinError(c.get_last_error())


def preferences():
    try:
        with winreg.OpenKey(winreg.HKEY_CURRENT_USER, PREFS) as handle:
            return dict((name, value) for name, value, _ in
                        (winreg.EnumValue(handle, i) for i in range(winreg.QueryInfoKey(handle)[1])))
    except FileNotFoundError:
        return {}


def store(data, default_catalog):
    if data["model"] not in MODELS:
        raise ValueError("请选择支持的模型")
    if data["key"].strip():
        write_key(data["key"].strip())
    with winreg.CreateKey(winreg.HKEY_CURRENT_USER, PREFS) as handle:
        for name in ("model", "folder", "catalog"):
            value = data[name]
            if name == "catalog" and value == default_catalog:
                value = ""
            winreg.SetValueEx(handle, name, 0, winreg.REG_SZ, value)
