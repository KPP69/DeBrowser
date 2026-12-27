// 用户在系统文件选择器中取消选择时，后端以「未选择文件」
// 返回。这不是错误：静默结束，不显示任何提示。
export const PICKER_CANCELLED = "未选择文件";
// 用户在代理核心启动期间点击停止取消启动时，后端以「代理核心启动已取消」返回，静默结束。
export const CORE_START_CANCELLED = "代理核心启动已取消";
