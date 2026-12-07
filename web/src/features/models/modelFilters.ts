/**
 * 统计筛选面板中正在收窄列表的条件数量。
 *
 * 模型家族和搜索框始终显示在工具栏中，不需要通过隐藏面板的计数提醒；
 * 只有渠道和状态收在筛选面板里，因此只统计这两个条件。
 */
export type ModelFilterState = {
  channel: number;
  status: string;
};

export function countActiveModelFilters(filters: ModelFilterState) {
  return (filters.channel !== 0 ? 1 : 0) + (filters.status !== "all" ? 1 : 0);
}
