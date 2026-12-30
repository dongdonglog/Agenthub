import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Search } from "./Search";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

describe("联网搜索", () => {
  it("初始只获取状态，确认搜索后用 POST 提交关键词并展示可信来源编号", async () => {
    const fetcher = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ enabled: true, provider: "searxng", summary: true, limit: 5 })))
      .mockResolvedValueOnce(new Response(JSON.stringify({
        items: [{ title: "官方文档", url: "https://example.org/docs", snippet: "<script>text</script>" }],
        points: [{ source: 1, text: "先看调度事件。" }],
      })));
    vi.stubGlobal("fetch", fetcher);
    render(<Search />);
    const input = await screen.findByLabelText("公开关键词");
    fireEvent.change(input, { target: { value: "  pod pending " } });
    expect(fetcher).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByText("搜索"));
    const cite = await screen.findByRole("link", { name: "来源 1" });
    expect(cite).toHaveAttribute("href", "https://example.org/docs");
    expect(screen.getByText("<script>text</script>")).toBeInTheDocument();
    expect(fetcher).toHaveBeenLastCalledWith("/admin/api/v1/search", expect.objectContaining({
      method: "POST", body: JSON.stringify({ query: "pod pending", summary: true }),
    }));
  });
  it("关闭时没有搜索请求，可以查看代理示例", async () => {
    const fetcher = vi.fn().mockResolvedValue(new Response(JSON.stringify({ enabled: false, provider: "off" })));
    vi.stubGlobal("fetch", fetcher);
    render(<Search />);
    expect(await screen.findByText("搜索")).toBeDisabled();
    fireEvent.click(screen.getByLabelText("配置代理"));
    expect(screen.getByText(/SEARXNG_OUTBOUND_PROXY=/)).toBeInTheDocument();
    expect(fetcher).toHaveBeenCalledTimes(1);
  });
});
