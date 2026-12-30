import { useState } from "react";
import { Link } from "react-router-dom";
import { api, qs } from "../api/client";
import { Badge, Button, Card, Field, Input, Select, Tabs, useAsync, useConfirm, useToast } from "./ui";

type Lesson = {
  topic: string; condition: string; conclusion: string; next: string;
  evidence: string; verified: boolean; hook?: string;
};
type Practice = "new" | "later" | "mastered" | "muted";
type Note = Lesson & {
  id: number; version: number; favorite: boolean; practice: Practice;
  question: string; sourceAt: string; run: string; conversation: string; generation: number;
  revisions: (Lesson & { at: string })[]; related?: Note[];
};
type Chapter = {
  updated?: string;
  title: string; principle: string;
  branches: { sources: number[]; signal: string; reason: string; check: string }[];
};
type Preferences = { enabled: boolean; paused: boolean; weekday: number; minute: number };
type Response = {
  available: boolean; bound?: boolean; model: boolean; timezone: string; channel: string;
  settings?: Preferences; page?: { chapters?: Chapter[]; notes: Note[]; start: string; end: string };
};
const row = { flexWrap: "wrap" } as const;
const stack = { gap: 10, overflowWrap: "anywhere" } as const;
const stateLabel = { new: "", later: "正常推荐", mastered: "不再推荐", muted: "不再推荐" };

function useReviews(filter: string, offset = 0, conversation?: string) {
  const path = "/learning" + qs({ filter, offset, conversation });
  return useAsync<Response>(() => api(path), [path]);
}

function useChange(reload: () => void) {
  const { show } = useToast();
  const [busy, setBusy] = useState(false);
  const change = async (method: string, path: string, value: unknown, message: string) => {
    setBusy(true);
    try {
      await api("/learning/" + path, { method, body: JSON.stringify(value) });
      show(message);
      reload();
    } catch (err) {
      show((err as Error).message, true);
      if (method !== "POST") reload();
    } finally { setBusy(false); }
  };
  return { busy, change };
}

function Source({ note }: { note: Note }) {
  return (
    <Link className="btn link" to={`/history/${encodeURIComponent(note.conversation)}/${note.generation}?run=${encodeURIComponent(note.run)}`}>
      原始问答 · {new Date(note.sourceAt).toLocaleDateString()}
    </Link>
  );
}

function Judgment({ lesson }: { lesson: Lesson }) {
  return (
    <div className="stack" style={{ gap: 4 }}>
      <div><span className="muted">适用条件　</span>{lesson.condition}</div>
      <div><span className="muted">判断依据　</span>{lesson.evidence || "缺少直接证据，请回看原始问答后补充。"}</div>
      <div><span className="muted">{lesson.verified ? "本次判断" : "待核实的假设"}　</span>{lesson.conclusion}</div>
      <div><span className="muted">下次先查　</span>{lesson.next}</div>
    </div>
  );
}

function Correction({ note, cancel, submit, busy }: {
  note: Note; cancel: () => void; submit: (lesson: Lesson) => void; busy: boolean;
}) {
  const { topic, condition, conclusion, evidence, next } = note;
  const [draft, setDraft] = useState({ topic, condition, conclusion, evidence, next, verified: false });
  const fields = { topic: "问题现象", condition: "适用条件", evidence: "新证据", conclusion: "当前判断", next: "下次先查" };
  return (
    <form className="form-grid" onSubmit={e => { e.preventDefault(); submit(draft); }}>
      {(Object.keys(fields) as (keyof typeof fields)[]).map(key => (
        <Field key={key} label={fields[key]}>
          <Input aria-label={fields[key]} maxLength={key === "topic" ? 64 : 320} required={key !== "evidence"}
            value={draft[key]} onChange={e => setDraft({ ...draft, [key]: e.target.value, verified: false })} />
        </Field>
      ))}
      <label><input type="checkbox" checked={draft.verified} disabled={draft.evidence.trim().length < 4}
        onChange={e => setDraft({ ...draft, verified: e.target.checked })} /> 已核对来源，证据支持当前判断且没有冲突。</label>
      <span className="muted small">未确认时保存为待核实，暂停推荐。修订记录仅本人可见。</span>
      <div className="row"><Button className="primary" disabled={busy}>{busy ? "正在保存…" : "保存修订"}</Button><Button type="button" onClick={cancel}>取消</Button></div>
    </form>
  );
}

function StudyChapter({ chapter }: { chapter: Chapter }) {
  return (
    <section className="stack" style={{ ...stack, borderTop: "1px solid var(--border)", paddingTop: 14 }}>
      <strong>{chapter.title}</strong>
      {chapter.updated && <div className="muted small">
        {chapter.branches.reduce((sum, b) => sum + b.sources.length, 0)} 条经验 · {new Date(chapter.updated).toLocaleDateString()} 更新

      </div>}
      <div>{chapter.principle}</div>
      {chapter.branches.map(branch => (
        <div key={branch.sources.join("-")} className="stack" style={{ ...stack, paddingLeft: 14, borderLeft: "2px solid var(--border)" }}>
          <div><strong>{branch.signal}</strong> <span className="muted small">{branch.sources.map(id => "#" + id).join("、")}</span></div>
          <div>{branch.reason}</div>
          <div>{branch.check}</div>
        </div>
      ))}
    </section>
  );
}

function ReviewItem({ note, reload, inline = false }: { note: Note; reload: () => void; inline?: boolean }) {
  const [mode, setMode] = useState<"read" | "edit">("read");
  const { busy, change } = useChange(reload);
  const confirm = useConfirm();
  const save = (data: { correction?: Lesson; practice?: Practice; favorite?: boolean }) =>
    change("PUT", "notes/" + note.id, { version: note.version, ...data }, "回顾已更新");
  const remove = async () => {
    if (await confirm({ title: "删除这条经验？", description: "同时移除修订记录，保留原始问答。", danger: true })) {
      await change("DELETE", "notes/" + note.id, { version: note.version }, "已删除经验");
    }
  };
  return (
    <div className="stack" style={{ ...stack, borderTop: "1px solid var(--border)", paddingTop: 14 }}>
      <div className="row" style={row}>
        <strong>{note.hook || note.topic}</strong> <span className="muted small">#{note.id}</span>
        <Badge kind={note.verified ? "ok" : "warn"}>{note.verified ? "有依据" : "待核实"}</Badge>
        {!!note.revisions.length && <Badge kind="brand">已纠正 {note.revisions.length} 次</Badge>}
        {note.practice !== "new" && note.practice !== "later" && <Badge>{stateLabel[note.practice]}</Badge>}
        {!inline && <Source note={note} />}
      </div>
      {mode === "edit" ? (
        <Correction note={note} busy={busy} cancel={() => setMode("read")} submit={correction => save({ correction })} />
      ) : (
        <>
          {!inline && <div className="muted">原问题　{note.question}</div>}
          <Judgment lesson={note} />
          {!!note.related?.length && (
            <details open>
              <summary>相似问题对照 · {note.related.length}</summary>
              {note.related.map(other => (
                <div className="stack" style={{ ...stack, marginTop: 10, paddingLeft: 14, borderLeft: "2px solid var(--border)" }} key={other.id}>
                  <div><Source note={other} /></div>
                  <Judgment lesson={other} />
                </div>
              ))}
            </details>
          )}
          {!!note.revisions.length && (
            <details>
              <summary>查看修订前的判断</summary>
              {note.revisions.map((item, i) => (
                <div key={i} className="muted" style={{ marginTop: 10 }}>
                  {new Date(item.at).toLocaleString()} · 旧版已停用
                  <Judgment lesson={item} />
                </div>
              ))}
            </details>
          )}
          <div className="row" style={row}>
            <Button disabled={busy} onClick={() => save({ favorite: !note.favorite })}>{note.favorite ? "取消收藏" : "收藏"}</Button>
            <Button onClick={() => setMode("edit")}>{note.verified ? "纠正" : "补充依据"}</Button>
            <Select aria-label="推荐状态" style={{ width: "auto" }} disabled={busy} value={note.practice === "mastered" ? "muted" : note.practice === "later" ? "new" : note.practice}
              onChange={e => save({ practice: e.target.value as Practice })}>
              <option value="new">正常推荐</option>
              <option value="muted">不再推荐</option>
            </Select>
            <Button className="link" disabled={busy} onClick={remove}>删除</Button>
          </div>
        </>
      )}
    </div>
  );
}

export function useConversationReviews(conversation: string) {
  const { data, error, reload } = useReviews("conversation", 0, conversation);
  return (message: string) => {
    const note = data?.page?.notes.find(n => n.conversation === conversation && "asst_" + n.run === message);
    if (!note || error) return null;
    return (
      <details style={{ marginTop: 10 }}>
        <summary className="btn link">个人回顾 · {note.topic}{note.revisions.length ? "（原判断已纠正）" : ""}</summary>
        <ReviewItem key={note.version} note={note} reload={reload} inline />
      </details>
    );
  };
}

function Schedule({ initial, timezone, reload }: { initial: Preferences; timezone: string; reload: () => void }) {
  const [draft, setDraft] = useState(initial);
  const { change, busy } = useChange(reload);
  const time = [Math.floor(draft.minute / 60), draft.minute % 60].map(x => String(x).padStart(2, "0")).join(":");
  return (
    <form className="form-grid" onSubmit={e => { e.preventDefault(); change("PUT", "settings", draft, "回顾设置已保存"); }}>
      <label><input type="checkbox" checked={draft.enabled} onChange={e => setDraft({ ...draft, enabled: e.target.checked })} /> 提炼新私聊中的重要问答</label>
      <div className="muted small">开启后，仅将本人之后的纯文字问答交给当前模型提炼。关闭后保留已有经验，停止提炼与提醒。</div>
      <div className="row" style={row}>
        <Select aria-label="每周提醒日" style={{ width: "auto" }} value={draft.weekday} onChange={e => setDraft({ ...draft, weekday: +e.target.value })}>
          {Array.from("日一二三四五六").map((day, i) => <option value={i} key={day}>每周{day}</option>)}
        </Select>
        <Input aria-label="提醒时间" style={{ width: "auto" }} type="time" required value={time} onChange={e => {
          const [h, m] = e.target.value.split(":").map(Number);
          if (Number.isFinite(m)) setDraft({ ...draft, minute: h * 60 + m });
        }} />
        <span className="muted small">{timezone}</span>
        <label><input type="checkbox" checked={draft.paused} onChange={e => setDraft({ ...draft, paused: e.target.checked })} /> 暂停提醒</label>
      </div>
      <div><Button disabled={busy} className="primary">保存回顾设置</Button></div>
    </form>
  );
}

export function Reviews({ settingsOnly = false }: { settingsOnly?: boolean }) {
  const [code, setCode] = useState("");
  const [filter, setFilter] = useState(settingsOnly ? "settings" : "week");
  const [offset, setOffset] = useState(0);
  const { data, error, loading, reload } = useReviews(filter, offset);
  const { change, busy } = useChange(reload);
  const { show } = useToast();
  const download = async () => {
    try {
      const result = await api<Response>("/learning?filter=export");
      if (!result.bound || !result.page) throw new Error("请重新绑定本人私聊");
      const link = document.createElement("a");
      link.href = URL.createObjectURL(new Blob([JSON.stringify(result.page.notes, null, 2)], { type: "application/json" }));
      link.download = "agenthub-reviews.json";
      link.click();
      URL.revokeObjectURL(link.href);
    } catch (err) { show((err as Error).message, true); }
  };
  if (error) return <Card title="个人回顾"><span className="danger-text">{error}</span> <Button onClick={reload}>重试</Button></Card>;
  if (!data) return null;
  if (!data.available && settingsOnly) return null;
  return (
    <Card title="个人回顾" actions={data.bound &&
      <div className="row" style={row}>
        <Button className="link" onClick={download}>导出全部</Button>
        <Button className="link" onClick={() => change("POST", "logout", {}, "已解除绑定")}>解除绑定</Button>
      </div>}>
      {!data.available ? <div className="muted">需要接入 PostgreSQL 和可验证身份的飞书或钉钉私聊。</div> :
        !data.bound || !data.settings ? (
          <form className="form-grid" onSubmit={e => { e.preventDefault(); change("POST", "bind", { code }, "已绑定本人私聊"); setCode(""); }}>
            <div>在{data.channel === "feishu" ? "飞书" : "钉钉"}私聊机器人发送 <code>/review bind</code>，将收到的一次性绑定码填到这里。</div>
            <Field label="绑定码" hint="5 分钟内有效。绑定后仅在当前浏览器显示本人的回顾，12 小时后过期。">
              <Input type="password" autoComplete="off" aria-label="绑定码" value={code} onChange={e => setCode(e.target.value)} />
            </Field>
            <div><Button className="primary" disabled={busy || !code.trim()}>绑定本人私聊</Button></div>
          </form>
        ) : (
          <div className="stack">
            {!data.model && <div className="muted">当前未启用提炼模型，回显模式不会生成经验。</div>}
            {(settingsOnly || !data.settings.enabled) && <Schedule initial={data.settings} timezone={data.timezone} reload={reload} />}
            {!settingsOnly && data.page && (
              <>
                <div className="row" style={{ ...row, justifyContent: "space-between" }}>
                  <Tabs value={filter} onChange={value => { setOffset(0); setFilter(value); }} items={[{ value: "week", label: "按周回顾" }, { value: "library", label: "知识体系" }, { value: "favorites", label: "我的收藏" }]} />
                  <Link className="btn link" to="/settings">提醒设置{data.settings.paused ? " · 已暂停" : ""}</Link>
                </div>
                {filter === "week" && <div className="row" style={row}>
                  <Button disabled={loading} onClick={() => setOffset(offset + 1)}>上一周</Button>
                  <span className="muted">{data.page.start} 至 {data.page.end}</span>
                  <Button disabled={loading || !offset} onClick={() => setOffset(offset - 1)}>下一周</Button>
                  <Button className="link" onClick={reload}>刷新</Button>
                </div>}
                {filter === "library" && <div className="row" style={row}>
                  <span className="muted small">新问答会补充已有主题。每条判断旁的编号对应下方原始经验。</span>
                  <Button className="link" onClick={reload}>刷新</Button>
                </div>}
                {filter === "week" && offset === 0 && !data.page.chapters?.length && (
                  <div className="muted small">{data.settings.enabled
                    ? "暂无近期更新。首次归纳需要至少两条可推荐的经验，已有主题可在知识体系中查看。"
                    : "个人回顾已关闭，可在提醒设置中开启。"}</div>
                )}
                {!!data.page.chapters?.length && <>
                  <strong>{filter === "library" ? "跨周知识体系" : "近期更新"}</strong>
                  {data.page.chapters.map(chapter => <StudyChapter key={JSON.stringify(chapter)} chapter={chapter} />)}
                </>}
                {!data.page.notes.length && <div className="muted">{filter === "week" ? "这周还没有新增或纠正的经验。" : "这里暂时没有经验。"}</div>}
                {data.page.chapters?.length && data.page.notes.length ? (
                  <details>
                    <summary>{filter === "library" ? "全部原始经验与修订" : "本周原始经验与修订"}（{data.page.notes.length}）</summary>
                    {data.page.notes.map(n => <ReviewItem key={n.id + "-" + n.version} note={n} reload={reload} />)}
                  </details>
                ) : data.page.notes.map(n => <ReviewItem key={n.id + "-" + n.version} note={n} reload={reload} />)}
              </>
            )}
          </div>
        )}
    </Card>
  );
}
