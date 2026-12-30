import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { History } from "../pages/History";
import { Reviews } from "./Reviews";

const lesson = {
  id: 42, run: "run_1", conversation: "dm", generation: 1, version: 2,
  sourceAt: "2026-12-28T00:00:00Z", practice: "new", favorite: false, revisions: [],
  topic: "任务排队", condition: "已有 Pod", evidence: "GPU 不足",
  conclusion: "节点资源不足", next: "检查调度事件", verified: true, quiz: "先查哪里？", quizAnswer: "看节点的调度事件。",
};
function init(payload: unknown) {
  const fetcher = vi.fn().mockImplementation(async () => new Response(JSON.stringify(payload)));
  vi.stubGlobal("fetch", fetcher);
  render(<MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}><Reviews /></MemoryRouter>);
  return fetcher;
}
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

describe("个人回顾", () => {
  it("从回顾链接直接展开，可收起再打开", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({
      items: [], total: 0, available: true, bound: false, channel: "feishu",
    }))));
    render(<MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }} initialEntries={["/history?review=1"]}><History /></MemoryRouter>);
    expect(await screen.findByLabelText("绑定码")).toBeInTheDocument();
    fireEvent.click(screen.getByText("收起回顾"));
    expect(screen.queryByLabelText("绑定码")).toBeNull();
    fireEvent.click(screen.getByText("个人回顾"));
    expect(await screen.findByLabelText("绑定码")).toBeInTheDocument();
  });
  it("将多轮经验直接合并展示", async () => {
    init({ available: true, bound: true, model: true, settings: { enabled: true },
      page: { notes: [lesson], chapters: [{ title: "容量够为什么排队？", principle: "区分总量与单机余量",
        branches: [{ sources: [42, 45], signal: "单机不足", reason: "不能跨机", check: "看单机余量" }],
        exercises: [1, 2, 3].map(i => ({ question: "情景" + i, answer: "推理" + i })) }] } });
    expect(await screen.findByRole("button", { name: "#42" })).toBeInTheDocument();
    expect(screen.getByText("#45")).toBeInTheDocument();
    fireEvent.click(screen.getByText("知识体系"));
    expect(await screen.findByText("跨周知识体系")).toBeInTheDocument();
    expect(screen.queryByText("情景1")).toBeNull();
    expect(screen.queryByText("查看解析")).toBeNull();
  });
  it("只有绑定本人后才展示内容", async () => {
    const fetcher = init({ available: true, bound: false, channel: "feishu" });
    const code = await screen.findByLabelText("绑定码");
    expect(code).toHaveAttribute("type", "password");
    fireEvent.change(code, { target: { value: "temporary" } });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "绑定本人私聊" })); });
    expect(fetcher).toHaveBeenCalledWith("/admin/api/v1/learning/bind", expect.objectContaining({
      method: "POST", body: JSON.stringify({ code: "temporary" }),
    }));
    expect(screen.queryByText("按周回顾")).toBeNull();
  });
  it("忽略遗留题目，收藏时提交当前版本", async () => {
    const fetcher = init({ available: true, bound: true, model: true, settings: { enabled: true },
      page: { notes: [{ ...lesson, related: [{ ...lesson, id: 23, conclusion: "资源池没有余量" }] }] } });
    expect(await screen.findByText("资源池没有余量")).toBeInTheDocument();
    expect(screen.queryByText("练习")).toBeNull();
    expect(screen.queryByText("先查哪里？")).toBeNull();
    await act(async () => { fireEvent.click(screen.getByText("收藏")); });
    await waitFor(() => expect(fetcher).toHaveBeenCalledWith("/admin/api/v1/learning/notes/42", expect.objectContaining({
      method: "PUT", body: JSON.stringify({ version: 2, favorite: true }),
    })));
  });
  it("待核实的经验不能练习，修改判断后须再次确认依据", async () => {
    init({ available: true, bound: true, model: true, settings: { enabled: true },
      page: { notes: [{ ...lesson, verified: false }] } });
    fireEvent.click(await screen.findByText("补充依据"));
    expect(screen.queryByText("练习")).toBeNull();
    const confirm = screen.getByRole("checkbox");
    fireEvent.click(confirm);
    fireEvent.change(screen.getByLabelText("当前判断"), { target: { value: "新结论" } });
    expect(confirm).not.toBeChecked();
  });
});
