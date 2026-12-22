import { panelStyles } from "./Panel";
import styles from "./Skeleton.module.css";

/**
 * Grey placeholder bars shown while a panel's first request is in flight, so the layout doesn't jump
 * when the data arrives. aria-busy + a visually hidden "Loading…" tell screen readers what's going on.
 * 面板第一次请求还没回来时显示的灰色占位条，数据到了布局也不会跳。aria-busy 加一段视觉上隐藏的「Loading…」告诉读屏软件发生了什么。
 */
export function Skeleton({ rows = 3 }: { rows?: number }) {
  return (
    <div className={styles.skeleton} aria-busy="true">
      <span className={panelStyles.srOnly}>Loading…</span>
      {Array.from({ length: rows }, (_, i) => (
        // Index keys are fine here: the rows are identical and never reorder. 这些行都一样、不会重排，用下标当 key 没问题。
        <div key={i} className={styles.bar} />
      ))}
    </div>
  );
}
