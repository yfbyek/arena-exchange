import { redirect } from "next/navigation";

/**
 * "/" has nothing of its own: send everyone to the one real page, /trade (PRD §5).
 * 首页没有内容，直接跳到唯一的页面 /trade（PRD §5）。
 */
export default function Home() {
  redirect("/trade");
}
