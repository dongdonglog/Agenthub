import { useEffect, useState } from "react";
import { NavLink, Outlet, useLocation } from "react-router-dom";
import { api, type Overview } from "../api/client";
import { useAsync } from "../components/ui";
import { Icon, type IconName } from "../components/Icon";
import { useTheme } from "../theme";

const groups: { title: string; items: [string, string, IconName][] }[] = [
  { title: "个人空间", items: [
    ["/", "个人回顾", "book"], ["/knowledge", "知识体系", "layers"], ["/favorites", "我的收藏", "star"],
  ] },
  { title: "查找资料", items: [
    ["/search", "互联网搜索", "search"], ["/history", "历史会话", "history"],
  ] },
  { title: "团队运维", items: [
    ["/workbench", "案件概览", "grid"], ["/cases", "案件", "folder"], ["/reports", "处置报告", "report"],
  ] },
  { title: "管理", items: [
    ["/system", "系统", "server"], ["/settings", "设置", "settings"],
  ] },
];

export function AppShell() {
  const { theme, toggle } = useTheme();
  const [open, setOpen] = useState(false);
  const { pathname } = useLocation();
  const { data } = useAsync<Overview>(() => api("/overview"), []);
  const active = groups.find(g => g.items.some(([url]) => url === pathname || pathname.startsWith(url + "/")));
  const channel = data?.channel === "dingtalk" ? "钉钉" : data?.channel === "feishu" ? "飞书" : "";
  const connected = data?.feishu === "connected";
  useEffect(() => {
    const close = (event: KeyboardEvent) => { if (event.key === "Escape") setOpen(false); };
    window.addEventListener("keydown", close);
    return () => window.removeEventListener("keydown", close);
  }, []);

  return (
    <div className="app">
      {open && <button className="nav-mask" onClick={() => setOpen(false)} aria-label="关闭菜单" />}
      <aside className={`sidebar ${open ? "open" : ""}`}>
        <div className="brand">
          <div className="brand-mark">AH</div>
          <div><div className="brand-name">AgentHub</div><div className="brand-sub">团队 AI 助手</div></div>
        </div>
        <nav className="nav" onClick={() => setOpen(false)}>
          {groups.map(group => <div key={group.title} className="nav-group">
            <div className="nav-label">{group.title}</div>
            {group.items.map(([url, label, icon]) => (
              <NavLink key={url} to={url} end={url === "/"} className={({ isActive }) => isActive ? "active" : ""}>
                <Icon name={icon} />{label}
              </NavLink>
            ))}
          </div>)}
        </nav>
        <div className="nav-version muted small">{data ? `AgentHub v${data.version} · ${data.runtime || "pi"}` : "AgentHub"}</div>
      </aside>
      <div className="main">
        <header className="topbar">
          <div className="row">
            <button className="btn ghost nav-toggle" onClick={() => setOpen(v => !v)} aria-label="菜单" aria-expanded={open}><Icon name="menu" /></button>
            <span className="muted">{active?.title || "系统管理"}</span>
          </div>
          <div className="row">
            {data && <span className={`connection ${connected ? "online" : ""}`}>
              {channel ? `${channel} ${connected ? "已连接" : "未连接"}` : "通道已关闭"}
            </span>}
            <button className="btn ghost" onClick={toggle} aria-label="切换主题" title="切换主题">
              <Icon name={theme === "light" ? "moon" : "sun"} />
            </button>
          </div>
        </header>
        <main className="content"><Outlet /></main>
      </div>
    </div>
  );
}
