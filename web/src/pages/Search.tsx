import { useEffect, useRef, useState } from "react";
import { api } from "../api/client";
import { Icon } from "../components/Icon";
import { Badge, Button, Card, Select, useAsync, useToast } from "../components/ui";

type Status = { enabled: boolean; provider: string; proxy: boolean; summary: boolean; limit: number; timeoutSeconds: number };
type Result = {
  items: { title: string; url: string; snippet: string }[];
  points?: { text: string; source: number }[];
  notice?: string;
};

function hostname(url: string) {
  try { return new URL(url).hostname; }
  catch { return "未知来源"; }
}

function Setup({ status }: { status: Status }) {
  const [provider, setProvider] = useState(status.enabled ? status.provider : "bundled");
  const [proxy, setProxy] = useState(!!status.proxy);
  const { show } = useToast();
  const bundled = provider === "bundled";
  const settings = [
    ...(bundled ? [] : ["AGENTHUB_SEARCH_PROVIDER=" + provider,
      provider === "brave" ? "AGENTHUB_SEARCH_API_KEY=YOUR_BRAVE_KEY" : "AGENTHUB_SEARCH_ENDPOINT=http://searxng:8080/search"]),
    ...(proxy ? [(bundled ? "SEARXNG_OUTBOUND_PROXY" : "AGENTHUB_SEARCH_PROXY") + "=http://proxy.example.org:3128"] : []),
    "AGENTHUB_SEARCH_LIMIT=5", "AGENTHUB_SEARCH_TIMEOUT_SECONDS=12", "AGENTHUB_SEARCH_SUMMARIZE=true",
  ].join("\n");
  return <details className="search-setup" open={!status.enabled}>
    <summary>搜索服务与代理配置</summary>
    <div className="stack">
      <p>由部署管理员将配置写入服务器的 <code>.env</code>，更新应用后生效。下方只生成示例，不读取或保存密钥。</p>
      <div className="row">
        <Select aria-label="搜索服务" value={provider} style={{ maxWidth: 280 }} onChange={e => setProvider(e.target.value)}>
          <option value="bundled">随项目部署 SearXNG</option>
          <option value="searxng">已有 SearXNG</option>
          <option value="brave">Brave Search API</option>
        </Select>
        <label><input type="checkbox" checked={proxy} onChange={e => setProxy(e.target.checked)} /> 配置代理</label>
      </div>
      <div>
        {proxy && <p>{bundled ? "代理用于 SearXNG 访问各搜索引擎。" : "代理用于 AgentHub 访问搜索服务。"}请将示例替换成容器可达的地址。</p>}
        <pre className="code-block">{settings}</pre>
        <Button onClick={async () => {
          try { await navigator.clipboard.writeText(settings); show("示例已复制，请替换占位值"); }
          catch { show("请手动复制上方示例", true); }
        }}>复制配置示例</Button>
      </div>
      {bundled && <div>首次部署时，使用仓库附带的组合文件启动服务。
        <pre className="code-block">docker compose -f docker-compose.yml -f docker-compose.search.yml up -d --build</pre>
      </div>}
      <a href="https://github.com/dongdonglog/Agenthub/blob/main/docs/search.md" target="_blank" rel="noreferrer">部署与排障说明 ↗</a>
    </div>
  </details>;
}

export function Search() {
  const { data, error, reload } = useAsync<Status>(() => api("/search"), []);
  const [query, setQuery] = useState("");
  const [summary, setSummary] = useState(true);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState("");
  const [result, setResult] = useState<Result>();
  const abort = useRef<AbortController>();
  useEffect(() => () => abort.current?.abort(), []);
  const run = async () => {
    if (!data?.enabled || busy || !query.trim()) return;
    const controller = new AbortController();
    abort.current = controller;
    setBusy(true);
    setFailure("");
    setResult(undefined);
    try {
      const answer = await api<Result>("/search", {
        method: "POST", signal: controller.signal, body: JSON.stringify({ query: query.trim(), summary: data.summary && summary }),
      });
      if (!controller.signal.aborted) setResult(answer);
    } catch (e) {
      if (!controller.signal.aborted) setFailure((e as Error).message);
    } finally { setBusy(false); }
  };
  return <div className="reading">
    <div className="reading-head">
      <div><h1>互联网搜索</h1><p>查找公开资料，回到原文核对依据。</p></div>
      {data && <Badge kind={data.enabled ? "ok" : ""}>{data.enabled ? (data.provider === "brave" ? "Brave Search" : "SearXNG") : "未启用"}</Badge>}
    </div>
    {error && <Card><span role="alert" className="danger-text">{error}</span> <Button onClick={reload}>重试</Button></Card>}
    {data && <>
      <Card>
        <form className="web-query" onSubmit={e => { e.preventDefault(); void run(); }}>
          <div className="query-row">
            <Icon name="search" size={21} />
            <input type="search" aria-label="公开关键词" maxLength={200} disabled={!data.enabled || busy}
              placeholder="输入公开关键词，例如 Kubernetes Pod Pending" value={query}
              onChange={e => { setQuery(e.target.value); setResult(undefined); setFailure(""); }} />
            {busy ? <Button type="button" onClick={() => abort.current?.abort()}>停止</Button> :
              <Button className="primary" disabled={!data.enabled || !query.trim()}>搜索</Button>}
          </div>
          {data.enabled && <div className="query-options">
            <label><input type="checkbox" disabled={!data.summary || busy} checked={data.summary && summary}
              onChange={e => setSummary(e.target.checked)} /> {data.summary ? "AI 摘要与出处" : "AI 摘要未启用"}</label>
            <span>{data.proxy ? "通过代理连接搜索服务" : data.provider === "searxng" ? "应用直连 SearXNG，外网代理由它配置" : "直连搜索服务"} · 最多 {data.limit} 条</span>
          </div>}
          <div className="muted small">{data.enabled
            ? "仅向搜索服务提交关键词。启用摘要会将关键词和结果摘录交给已配置的模型。请勿输入内部信息。"
            : "尚未配置搜索服务。管理员可在下方选择接入方式。"}</div>
        </form>
        {busy && <p role="status">正在查询公开资料{data.summary && summary ? "并核对引用" : ""}…</p>}
        {failure && <p role="alert" className="danger-text">{failure}</p>}
      </Card>
      {result && <div aria-live="polite" className="results">
        {result.notice && <div className="muted">{result.notice}</div>}
        {!!result.points?.length && <div className="summary-panel">
          <strong>AI 摘要</strong>
          {result.points.map(({ text, source }, i) => <p key={i}>{text} <a target="_blank" rel="noreferrer"
            href={result.items[source - 1].url} aria-label={"来源 " + source}>[{source}]</a></p>)}
          <span className="muted small">根据搜索摘录生成，请核对原文。</span>
        </div>}
        {result.items.map((item, i) => <article key={item.url}>
          <div className="muted small">[{i + 1}]　{hostname(item.url)}</div>
          <a target="_blank" rel="noreferrer" href={item.url}>{item.title} <Icon name="external" size={15} /></a>
          {item.snippet && <p>{item.snippet}</p>}
        </article>)}
      </div>}
      <div className="search-help">
        <div>在飞书或钉钉发送 <code>/search 公开关键词</code> 或 <code>联网搜索：公开关键词</code> 也能检索。</div>
        <Setup status={data} />
      </div>
    </>}
  </div>;
}
