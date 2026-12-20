import React, { useEffect, useState } from 'react';
import { Globe2, Info, LayoutPanelLeft, Puzzle, Search, ShieldCheck, Flame } from 'lucide-react';
import { api } from './api';
import { InlineSelect } from './inline-select';
import { BrowserCookies } from './browser-cookies';
import { BrowserExtensions } from './browser-extensions';
import './browser-settings.css';
import { useTranslation } from "./interface-language.mjs";
import { localizeBackendMessage } from "./backend-message.mjs";

const sections = [
  { id: 'general', title: '新标签页', icon: Globe2, search: '启动 新标签页 主页 默认 地址 网址' },
  { id: 'appearance', title: '外观', icon: LayoutPanelLeft, search: '外观 标签栏 布局 横排 竖排' },
  { id: 'privacy', title: '隐私与网站数据', icon: ShieldCheck, search: '隐私 cookie 网站数据 权限 清除 浏览记录' },
  { id: 'extensions', title: '扩展', icon: Puzzle, search: '扩展 插件 管理 安装 Firefox' },
  { id: 'about', title: '关于浏览器', icon: Info, search: '关于 浏览器 Firefox 版本' },
];
export function BrowserSettingsPage({ tab, currentHome, layout, onLayoutChange, onSaved, onInternal, onSectionChange }) {
  const tr = useTranslation();
  const [section, setSection] = useState(tab.url.split('#')[1] || 'general'), [query, setQuery] = useState('');
  const [home, setHome] = useState(currentHome || 'https://www.bing.com/'), [savedHome, setSavedHome] = useState(currentHome || 'https://www.bing.com/');
  const [saving, setSaving] = useState(false), [error, setError] = useState(''), [saved, setSaved] = useState(false);
  const [loading, setLoading] = useState(true);
  const [info, setInfo] = useState(null);
  useEffect(() => { let live = true; api('/browser/info', {}).then(value => { if (live) setInfo(value); }).catch(() => { if (live) setInfo({ error: true }); }); return () => { live = false; }; }, []);
  useEffect(() => { const next = tab.url.split('#')[1]; if (sections.some(item => item.id === next)) { setSection(next); setQuery(''); } }, [tab.url]);
  useEffect(() => {
    let live = true;
    api('/browser/preferences').then(result => { if (live) { setHome(result.browser_home_url); setSavedHome(result.browser_home_url); } }).catch(error => { if (live) setError(error.message); }).finally(() => { if (live) setLoading(false); });
    return () => { live = false; };
  }, []);
  const changeSection = id => { setSection(id); setQuery(''); onSectionChange?.(id); };
  const save = async event => {
    event.preventDefault(); setSaving(true); setError(''); setSaved(false);
    try { const result = await api('/browser/preferences', { browser_home_url: home }); setHome(result.browser_home_url); setSavedHome(result.browser_home_url); setSaved(true); onSaved(result); }
    catch (error) { setError(error.message); }
    finally { setSaving(false); }
  };
  const cookieTab = tab;
  const visible = query.trim() ? sections.filter(item => `${item.title} ${item.search} ${tr(item.title)} ${tr(item.search)}`.toLowerCase().includes(query.trim().toLowerCase())) : sections.filter(item => item.id === section);
  return <section className="browser-settings-page" aria-label={tr("浏览器设置")}>
    <header className="browser-settings-top"><h1><Flame size={21} className="firefox-mark" /> Firefox · {tr("设置")}</h1><label className="browser-settings-search"><Search size={16} /><input aria-label={tr("搜索浏览器设置")} placeholder={tr("搜索设置")} value={query} onChange={event => setQuery(event.target.value)} /></label></header>
    <div className="browser-settings-layout">
      <nav className="browser-settings-nav" aria-label={tr("浏览器设置分类")}>{sections.map(({ id, title, icon: Icon }) => <button key={id} aria-label={tr(title)} aria-description={id === 'general' && home !== savedHome ? tr("有未保存的更改") : undefined} aria-current={!query && section === id ? 'page' : undefined} onClick={() => changeSection(id)}><Icon size={17} /><span>{tr(title)}</span>{id === 'general' && home !== savedHome && <span className="settings-unsaved-dot" title={tr("有未保存的更改")} />}</button>)}</nav>
      <div className="browser-settings-compact-nav"><InlineSelect aria-label={tr("浏览器设置分类")} value={section} onValueChange={changeSection}>
        {sections.map(item => <option value={item.id} key={item.id}>{tr(item.title)}</option>)}
      </InlineSelect></div>
      <div className="browser-settings-content">
        {visible.length === 0 && <div className="browser-settings-no-results"><Search size={24} /><h2>{tr("没有找到相关设置")}</h2><p>{tr("试试“标签页”“Cookie”或“扩展”。")}</p></div>}
        {visible.map(item => <section key={item.id} className="browser-settings-section" aria-label={tr(item.title)}>
          <h2>{tr(item.title)}</h2>
          {item.id === 'general' && <><p>{tr("设置打开新网页时访问的网站。")}</p><form className="browser-setting-form" onSubmit={save}>
            <label className="browser-setting-field">{tr("新标签页地址")}<input type="url" aria-label={tr("新标签页地址")} required maxLength={8192} value={home} disabled={saving || loading} spellCheck="false" autoComplete="off" onChange={event => { setHome(event.target.value); setSaved(false); }} /></label>

            <div className="browser-setting-actions"><button className="primary" disabled={saving || loading || home === savedHome}>{saving ? tr("正在保存…") : tr("保存地址")}</button>{saved && <span role="status">{tr("已保存")}</span>}</div>
            {error && <p className="browser-settings-error" role="alert">{localizeBackendMessage(error, tr)}</p>}
          </form></>}
          {item.id === 'appearance' && <><p>{tr("调整网页与文件编辑器的标签栏。")}</p><div className="browser-setting-row"><div><h3>{tr("标签栏布局")}</h3><p>{tr("立即生效，保存在本机。")}</p></div><InlineSelect aria-label={tr("标签栏布局")} value={layout} onValueChange={onLayoutChange}><option value="horizontal">{tr("横排（顶部）")}</option><option value="vertical">{tr("竖排（左侧）")}</option></InlineSelect></div><p>{tr("浏览器设置页跟随 Cage 当前的字体与配色。")}</p></>}
          {item.id === 'privacy' && <><p>{tr("管理网站保存在当前浏览会话中的数据和访问权限。")}</p>
            <BrowserCookies key={cookieTab.id} tab={cookieTab} onClose={() => changeSection('general')} />
          </>}
          {item.id === 'extensions' && <><p>{tr("添加与管理 Cage 浏览器使用的扩展。")}</p><BrowserExtensions onInternal={onInternal} /></>}
          {item.id === 'about' && <><p>{tr("Cage 浏览器由环境内的 Firefox 承载。网页、扩展和网站数据随当前 Cage 环境保存。")}</p><div className="browser-setting-row"><div><h3>{tr("浏览器引擎")}</h3><p>{info?.product || (info?.error ? tr("版本信息暂时不可用") : tr("正在读取版本…"))}</p></div></div><p>{tr("下载文件通过 Cage 保存到下载暂存目录，可从下载面板另存为。")}</p></>}

        </section>)}
      </div>
    </div>
  </section>;
}
