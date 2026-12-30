import { useConversationReviews } from "../components/Reviews";
import { useState } from "react";
import { Link, useParams } from "react-router-dom";
import { api } from "../api/client";
import { Badge, Breadcrumbs, Button, Card, Collapsible, CopyButton, Field, Input, PageHeader, Pagination, Skeleton, useAsync, useConfirm, useToast } from "../components/ui";

type Message = { ID: string; Role: string; Text: string; CreatedAt: string; Status: string; MsgType: string };
type Run = { ID: string; ChatID: string; Round: number; State: string; Output: string; Error: string; StartedAt: string; InputTokens: number; OutputTokens: number };
type Detail = { id: string; profile?: string; priority?: number | null; messages: Message[]; runs: Run[] };
type RunEvent = { kind: string; name?: string; detail?: string; duration_ms?: number; created_at: string };
type Artifact = { id: string; name: string; kind: string; size: number; created_at: string };
type Delivery = { IdempotencyKey: string; Kind: string; Name: string; State: string; Error: string; Attempts: number; SendStartedAt?: string };
type RunDetail = { run: Run; events: RunEvent[]; artifacts: Artifact[]; deliveries: Delivery[] };

export function SessionDetail() {
  // 单会话可能积累上百条消息与运行，一次全渲染会让页面很长；这里做客户端分页。
  const MESSAGE_PAGE_SIZE = 20;
  const RUN_PAGE_SIZE = 20;
  const [messagePage, setMessagePage] = useState(1);
  const [runPage, setRunPage] = useState(1);
  const { id = "" } = useParams();
  const conv = decodeURIComponent(id);
  const reviewFor = useConversationReviews(conv);
  const { data, loading, error, reload } = useAsync<Detail>(() => api(`/sessions/${encodeURIComponent(conv)}`), [conv]);
  const [priority, setPriority] = useState("");
  const [selectedRun, setSelectedRun] = useState("");
  const { show } = useToast();
  const confirm = useConfirm();

  const resetSession = async () => {
    if (!(await confirm({
      title: "重置本会话？",
      description: "会停止活动运行、清空排队并开启新代；历史消息保留。",
      confirmText: "重置",
      danger: true,
    }))) return;
    try {
      await api(`/sessions/${encodeURIComponent(conv)}/reset`, { method: "POST" });
      show("会话已重置");
      reload();
    } catch (err) {
      show((err as Error).message, true);
    }
  };

  const applyConfig = async () => {
    if (!(await confirm({
      title: "把当前配置应用到本会话？",
      description: "会同步模型、MCP、技能到工作区，并更新当前代的 Profile 绑定；下一批运行生效。",
      confirmText: "应用",
    }))) return;
    try {
      const result = await api<{ profile: string }>(`/sessions/${encodeURIComponent(conv)}/apply-config`, { method: "POST" });
      show(`已应用配置：${result.profile}`);
      reload();
    } catch (err) {
      show((err as Error).message, true);
    }
  };

  const savePriority = async () => {
    try {
      await api(`/sessions/${encodeURIComponent(conv)}/priority`, {
        method: "PUT",
        body: JSON.stringify({ priority: Number(priority) || 0 }),
      });
      show("优先级已更新");
      reload();
    } catch (err) {
      show((err as Error).message, true);
    }
  };

  if (loading && !data) return <Skeleton height={320} />;
  if (error) return <Card title="加载失败"><p className="danger-text">{error}</p></Card>;
  if (!data) return null;

  return (
    <div className="stack">
      <div>
        <Breadcrumbs items={[{ label: "在线会话", to: "/sessions" }, { label: data.messages[0]?.ID ?? conv }]} />
        <PageHeader
          title="会话详情"
          description={
            <span className="row" style={{ gap: 8 }}>
              <span className="mono">{conv.length > 48 ? `${conv.slice(0, 48)}…` : conv}</span>
              <CopyButton value={conv} />
            </span>
          }
          actions={
            <div className="row" style={{ gap: 8 }}>
              <Button onClick={applyConfig}>应用当前配置</Button>
              <Button className="danger" onClick={resetSession}>重置会话</Button>
              <Link className="btn" to="/sessions">返回列表</Link>
            </div>
          }
        />
      </div>

      <Card title="调度优先级" actions={<span className="muted small">数值越大越优先；留空表示默认</span>}>
        <div className="row">
          <Input
            style={{ width: 120 }}
            type="number"
            placeholder={data.priority == null ? "默认" : String(data.priority)}
            value={priority}
            onChange={(event) => setPriority(event.target.value)}
          />
          <Button onClick={savePriority}>保存</Button>
        </div>
      </Card>

      <Card title={`消息 · ${data.messages.length}`}>
        <div className="stack" style={{ gap: 10 }}>
          {data.messages.slice((messagePage - 1) * MESSAGE_PAGE_SIZE, messagePage * MESSAGE_PAGE_SIZE).map((message) => (
            <div key={message.ID} style={{ borderBottom: "1px solid var(--border)", paddingBottom: 10 }}>
              <div className="row" style={{ justifyContent: "space-between" }}>
                <Badge kind={message.Role === "assistant" ? "brand" : ""}>{message.Role === "assistant" ? "助手" : "用户"}</Badge>
                <span className="muted small">{new Date(message.CreatedAt).toLocaleString()}</span>
              </div>
              <div style={{ marginTop: 6 }}><Collapsible text={message.Text} /></div>
              {message.Role === "assistant" && reviewFor(message.ID)}
            </div>
          ))}
          {data.messages.length === 0 ? <div className="muted">还没有消息</div> : null}
        </div>
        {data.messages.length > MESSAGE_PAGE_SIZE ? (
          <Pagination page={messagePage} size={MESSAGE_PAGE_SIZE} total={data.messages.length} onChange={setMessagePage} />
        ) : null}
      </Card>

      <Card title={`运行 · ${data.runs.length}`}>
        <div className="table-wrap">
          <table>
            <thead><tr><th>轮次</th><th>运行</th><th>状态</th><th>Token</th><th>开始</th><th>输出</th><th /></tr></thead>
            <tbody>
              {data.runs.slice((runPage - 1) * RUN_PAGE_SIZE, runPage * RUN_PAGE_SIZE).map((run) => (
                <tr key={run.ID}>
                  <td className="mono">{run.Round ? `#${run.Round}` : "—"}</td>
                  <td className="mono">{run.ID}</td>
                  <td><Badge kind={run.State === "completed" ? "ok" : run.State === "failed" ? "danger" : "warn"}>{run.State}</Badge></td>
                  <td className="nowrap">{run.InputTokens}/{run.OutputTokens}</td>
                  <td className="nowrap muted">{run.StartedAt ? new Date(run.StartedAt).toLocaleString() : "—"}</td>
                  <td className="muted" style={{ maxWidth: 420 }}>{(run.Output || run.Error || "—").slice(0, 160)}</td>
                  <td><Button className="link" onClick={() => setSelectedRun(run.ID)}>详情</Button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {data.runs.length > RUN_PAGE_SIZE ? (
          <Pagination page={runPage} size={RUN_PAGE_SIZE} total={data.runs.length} onChange={setRunPage} />
        ) : null}
      </Card>

      {selectedRun ? <RunDetailPanel runId={selectedRun} onClose={() => setSelectedRun("")} /> : null}
    </div>
  );
}

function RunDetailPanel({ runId, onClose }: { runId: string; onClose: () => void }) {
  const { data, loading, error, reload } = useAsync<RunDetail>(() => api(`/runs/${encodeURIComponent(runId)}`), [runId]);
  const { show } = useToast();
  const retryDelivery = async (key: string) => {
    try {
      await api(`/deliveries/${encodeURIComponent(key)}/retry`, { method: "POST" });
      show("已重新投递");
      reload();
    } catch (err) {
      show((err as Error).message, true);
    }
  };
  return (
    <Card title="运行详情" actions={<Button className="link" onClick={onClose}>关闭</Button>}>
      {loading && !data ? <Skeleton height={120} /> : null}
      {error ? <div className="danger-text">{error}</div> : null}
      {data ? (
        <div className="stack">
          <div className="muted small mono">{runId} · {data.run.State}</div>
          <div>
            <div className="muted small" style={{ marginBottom: 6 }}>执行轨迹</div>
            {data.events.length === 0 ? <div className="muted">没有轨迹事件</div> : (
              <div className="table-wrap">
                <table>
                  <thead><tr><th>类型</th><th>名称</th><th>耗时</th><th>详情</th></tr></thead>
                  <tbody>
                    {data.events.map((event, index) => (
                      <tr key={`${event.created_at}-${index}`}>
                        <td>{event.kind}</td>
                        <td className="mono">{event.name || "—"}</td>
                        <td>{event.duration_ms ? `${event.duration_ms} ms` : "—"}</td>
                        <td className="muted" style={{ maxWidth: 420, wordBreak: "break-all" }}>{event.detail || "—"}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
          <div>
            <div className="muted small" style={{ marginBottom: 6 }}>交付物</div>
            {data.artifacts?.length ? (
              <div className="stack" style={{ gap: 6 }}>
                {data.artifacts.map((artifact) => (
                  <div className="row" key={artifact.id} style={{ justifyContent: "space-between" }}>
                    <span className="mono">{artifact.name} · {formatSize(artifact.size)}</span>
                    <a className="btn link" href={`/admin/api/v1/artifacts/${encodeURIComponent(artifact.id)}`}>下载</a>
                  </div>
                ))}
              </div>
            ) : <div className="muted">本次运行没有交付物</div>}
          </div>
          <div>
            <div className="muted small" style={{ marginBottom: 6 }}>投递状态</div>
            {data.deliveries?.length ? (
              <div className="table-wrap">
                <table>
                  <thead><tr><th>类型</th><th>状态</th><th>尝试</th><th>错误</th><th /></tr></thead>
                  <tbody>
                    {data.deliveries.map((delivery) => (
                      <tr key={delivery.IdempotencyKey}>
                        <td>{delivery.Kind || "text"}{delivery.Name ? ` · ${delivery.Name}` : ""}</td>
                        <td><Badge kind={delivery.State === "ambiguous" || delivery.State === "failed" ? "danger" : delivery.State === "sent" ? "ok" : "warn"}>{delivery.State}</Badge></td>
                        <td>{delivery.Attempts}</td>
                        <td className="muted" style={{ maxWidth: 420, wordBreak: "break-all" }}>{delivery.Error || "—"}</td>
                        <td>{delivery.State === "ambiguous" || delivery.State === "failed" ? (
                          <Button className="link" onClick={() => retryDelivery(delivery.IdempotencyKey)}>重试</Button>
                        ) : null}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            ) : <div className="muted">没有投递记录</div>}
          </div>
        </div>
      ) : null}
    </Card>
  );
}

function formatSize(bytes: number) {
  if (bytes >= 1024 * 1024) return `${(bytes / 1024 / 1024).toFixed(1)} MB`;
  if (bytes >= 1024) return `${(bytes / 1024).toFixed(0)} KB`;
  return `${bytes} B`;
}
