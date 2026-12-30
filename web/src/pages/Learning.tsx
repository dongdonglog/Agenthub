import { Link } from "react-router-dom";
import { Icon } from "../components/Icon";
import { Reviews } from "../components/Reviews";

const copy = {
  week: ["个人回顾", "从最近的问答中，找出值得记住的判断和依据。"],
  library: ["知识体系", "按主题串起不同时间的问答，比较相似现象背后的不同原因。"],
  favorites: ["我的收藏", "集中查看你在聊天或后台收藏的经验。"],
};

export function Learning({ view }: { view: keyof typeof copy }) {
  const [title, subtitle] = copy[view];
  return <div className="reading">
    <div className="reading-head">
      <div><h1>{title}</h1><p>{subtitle}</p></div>
      <Link to={view === "week" ? "/knowledge" : "/"} className="btn">
        {view === "week" ? "查看知识体系" : "回到个人回顾"}<Icon name="arrow" size={16} />
      </Link>
    </div>
    <Reviews key={view} view={view} />
    {view === "week" && <div className="quick-links">
      <Link to="/search"><Icon name="search" size={22} /><div><strong>互联网搜索</strong><span>检索公开资料，核对原始出处</span></div><Icon name="arrow" /></Link>
      <Link to="/history"><Icon name="history" size={22} /><div><strong>历史会话</strong><span>回看消息、回答和执行记录</span></div><Icon name="arrow" /></Link>
    </div>}
  </div>;
}
