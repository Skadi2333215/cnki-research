package main

// 控制台：跨任务复用的设置。任务开始时复制一份，之后的修改只影响下一次任务。

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/danieljoos/wincred"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Profile 是一套 AI 服务配置。密钥不在这里，放在 Windows 凭据管理器。
type Profile struct {
	ID, Name, Base, Model string
}

// Defaults 是新任务自动带上的检索条件。
type Defaults struct {
	Span   int      // 近几年，0 表示不限
	Limit  int      // 最多收录篇数
	Levels []string // 来源类别
}

// Pace 是两次翻页之间的等待秒数范围。
type Pace struct{ Min, Max int }

type Console struct {
	Profiles     []Profile
	Active       string
	Folder       string
	FolderChosen bool `json:",omitempty"` // 区分用户选择和旧版自动保存的默认目录
	Pace         Pace
	Defaults     Defaults
}

// ProfileView 是给界面看的配置，带上是否已保存密钥。
type ProfileView struct {
	Profile
	HasKey bool
}

var levels = []string{"CSSCI", "北大核心"}

var dataDir = func() string {
	d, _ := os.UserConfigDir()
	d = windowsFolder(d, windows.FOLDERID_RoamingAppData)
	if d == "" {
		return ""
	}
	return filepath.Join(d, "CNKIResearch")
}()

var credPrefix = "CNKIResearch/"

var legacyKey = `Software\CNKIResearch`

func consolePath() string { return filepath.Join(dataDir, "console.json") }

func defaultConsole() Console {
	desktop := windowsFolder("", windows.FOLDERID_Desktop)
	if desktop == "" {
		desktop = filepath.Join(dataDir, "知网检索结果")
	}
	return Console{
		Folder:   desktop,
		Pace:     Pace{2, 6},
		Defaults: Defaults{Span: 10, Limit: 100, Levels: []string{"CSSCI"}},
	}
}

func loadConsole() (Console, error) {
	c := defaultConsole()
	defaultFolder := c.Folder
	b, err := os.ReadFile(consolePath())
	switch {
	case errors.Is(err, os.ErrNotExist):
		migrateRegistry(&c)
	case err != nil:
		return c, err
	case json.Unmarshal(b, &c) != nil:
		return defaultConsole(), errors.New("控制台设置文件损坏，已恢复默认设置")
	}
	documents := windowsFolder("", windows.FOLDERID_Documents)
	if documents == "" {
		documents = dataDir
	}
	oldDefault := filepath.Join(documents, "知网检索结果")
	if c.Folder == "" || (!c.FolderChosen && strings.EqualFold(filepath.Clean(c.Folder), oldDefault)) {
		c.Folder = defaultFolder
	}
	return c, nil
}

// migrateRegistry 读取旧版保存在注册表里的配置。
func migrateRegistry(c *Console) {
	k, err := registry.OpenKey(registry.CURRENT_USER, legacyKey, registry.QUERY_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	raw, _, err := k.GetStringValue("settingsGo")
	if err != nil {
		return
	}
	var old struct {
		Profiles []Profile
		Active   string
		Folder   string
		Min, Max int
	}
	if json.Unmarshal([]byte(raw), &old) != nil {
		return
	}
	c.Profiles, c.Active = old.Profiles, old.Active
	if old.Folder != "" {
		c.Folder = old.Folder
	}
	if old.Min >= 1 && old.Max >= old.Min {
		c.Pace = Pace{old.Min, old.Max}
	}
}

func saveConsole(c Console) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(consolePath(), b)
}

func writeAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (c Console) profile(id string) (Profile, bool) {
	for _, p := range c.Profiles {
		if p.ID == id {
			return p, true
		}
	}
	return Profile{}, false
}

func (c Console) views() []ProfileView {
	out := make([]ProfileView, 0, len(c.Profiles))
	for _, p := range c.Profiles {
		out = append(out, ProfileView{p, p.Base == planBase && session.ready.Load() || secret(p) != ""})
	}
	return out
}

func credTarget(id string) string {
	if id == "legacy" {
		return credPrefix + "DeepSeek"
	}
	return credPrefix + id
}

func secret(p Profile) string {
	if p.Base == planBase {
		return ""
	}
	if c, err := wincred.GetGenericCredential(credTarget(p.ID)); err == nil {
		return string(c.CredentialBlob)
	}
	if p.Base == "https://api.deepseek.com" {
		return strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY"))
	}
	return ""
}

func storeSecret(id, key string) error {
	c := wincred.NewGenericCredential(credTarget(id))
	c.CredentialBlob = []byte(key)
	c.Persist = wincred.PersistLocalMachine
	return c.Write()
}

func dropSecret(id string) {
	if c, err := wincred.GetGenericCredential(credTarget(id)); err == nil {
		c.Delete()
	}
}

func validBase(base string) bool {
	u, err := url.Parse(base)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

func cleanProfile(p Profile) (Profile, error) {
	p.Name = strings.TrimSpace(p.Name)
	p.Model = strings.TrimSpace(p.Model)
	p.Base = strings.TrimRight(strings.TrimSpace(p.Base), "/")
	if p.Name == "" || p.Model == "" || (p.Base != planBase && !validBase(p.Base)) {
		return p, errors.New("请填写配置名称、模型和以 https:// 开头的服务地址")
	}
	return p, nil
}

// putProfile 新增或修改一套配置。修改服务地址时必须重新输入密钥，避免把旧密钥发给新地址。
func (c *Console) putProfile(p Profile, key string) error {
	p, err := cleanProfile(p)
	if err != nil {
		return err
	}
	key = strings.TrimSpace(key)
	i := slices.IndexFunc(c.Profiles, func(o Profile) bool { return o.ID == p.ID })
	if i >= 0 && (c.Profiles[i].Base == planBase) != (p.Base == planBase) {
		return errors.New("请新增配置以切换登录方式")
	}
	if p.Base == planBase {
		if key != "" || !session.ready.Load() {
			return errors.New("请先登录 ChatGPT，无需填写密钥")
		}
		if i < 0 {
			p.ID = token()
		}
	} else if i < 0 {
		p.ID = token()
		if key == "" {
			return errors.New("请输入密钥")
		}
	} else if c.Profiles[i].Base != p.Base && key == "" {
		return errors.New("服务地址改了，请重新输入这个服务的密钥")
	}
	if key != "" {
		if err := storeSecret(p.ID, key); err != nil {
			return err
		}
	}
	if i < 0 {
		c.Profiles = append(c.Profiles, p)
	} else {
		c.Profiles[i] = p
	}
	if c.Active == "" || i < 0 && len(c.Profiles) == 1 {
		c.Active = p.ID
	}
	return nil
}

func (c *Console) deleteProfile(id string) error {
	i := slices.IndexFunc(c.Profiles, func(o Profile) bool { return o.ID == id })
	if i < 0 {
		return errors.New("这套配置不存在")
	}
	c.Profiles = slices.Delete(c.Profiles, i, i+1)
	if c.Active == id {
		c.Active = ""
		if len(c.Profiles) > 0 {
			c.Active = c.Profiles[0].ID
		}
	}
	dropSecret(id)
	return nil
}

func (c *Console) setActive(id string) error {
	if _, ok := c.profile(id); !ok {
		return errors.New("这套配置不存在")
	}
	c.Active = id
	return nil
}

func (c *Console) setGeneral(folder string, pace Pace, d Defaults) error {
	folder = strings.TrimSpace(folder)
	if !filepath.IsAbs(folder) {
		return errors.New("请选择完整的结果文件夹")
	}
	if pace.Min < 1 || pace.Max < pace.Min || pace.Max > 120 {
		return errors.New("翻页间隔请设在 1 到 120 秒之间，且最短不大于最长")
	}
	if d.Span < 0 || d.Span > 100 || d.Limit < 1 || d.Limit > 2000 {
		return errors.New("默认年份范围或篇数不合理")
	}
	d.Levels = cleanLevels(d.Levels)
	c.FolderChosen = c.FolderChosen || c.Folder != folder
	c.Folder, c.Pace, c.Defaults = folder, pace, d
	return nil
}

func cleanLevels(in []string) []string {
	out := []string{}
	for _, l := range levels {
		if slices.Contains(in, l) {
			out = append(out, l)
		}
	}
	return out
}
