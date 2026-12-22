import { useId, type ReactNode } from "react";
import styles from "./Panel.module.css";

/**
 * A titled box; every section of /trade is one. The <section> is labelled by its <h2>, which makes it a
 * named "region": screen readers can jump between panels, and tests can find one with
 * getByRole("region", { name: "Balances 余额" }). Also re-exports the shared class names.
 * 带标题的方框，交易页每个区块都是一个。<section> 用自己的 <h2> 作为名字，就成了有名字的「区域」：读屏软件可以在面板之间跳转，
 * 测试也能用 getByRole("region", { name: "Balances 余额" }) 找到它。同时导出共用的样式类名。
 */
export function Panel({ title, children }: { title: string; children: ReactNode }) {
  // useId: a stable id that is the same on the server render and in the browser (no hydration mismatch).
  // useId：服务器渲染和浏览器里都一样的稳定 id（不会出现水合不一致）。
  const titleId = useId();
  return (
    <section className={styles.panel} aria-labelledby={titleId}>
      <h2 id={titleId} className={styles.title}>
        {title}
      </h2>
      {children}
    </section>
  );
}

/** Shared CSS-module classes (row, num, bid, ask, error, muted, button, table, empty). 共用的 CSS Module 类名。 */
export { styles as panelStyles };
