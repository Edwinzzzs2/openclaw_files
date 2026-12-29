import {
  APIError,
  contentURL,
  createFolder,
  createUser,
  deleteSelection,
  deleteUser,
  downloadURL,
  extractSelection,
  listFiles,
  listOperationAudit,
  listTokenProviders,
  listUsers,
  loadAdminSettings,
  loadArchiveTransferPlan,
  loadContentTransferPlan,
  loadOpenClawStatus,
  loadRecent,
  loadStructuredPreview,
  loadTokenUsage,
  loadTransferStatus,
  login,
  logout,
  moveSelection,
  prepareSelectionArchive,
  probeTransferEndpoint,
  renameSelection,
  runOpenClawAction,
  saveAdminSettings,
  saveTokenProviderAliases,
  session,
  updateUser,
} from "./api.js";
import { UploadQueue } from "./uploads.js";

const TRANSFER_DISCOVERY_TIMEOUT = 5000;
const LAN_STATUS_TIMEOUT = 4000;
const LAN_RECOVERY_TIMEOUT = 15000;
const STUN_STATUS_TIMEOUT = 7000;
const IOS_IN_APP_DOWNLOAD_LIMIT = 256 * 1024 * 1024;
const DOWNLOAD_HISTORY_KEY = "clawfiles-download-history";
const MAX_DOWNLOAD_HISTORY = 50;

const fileNameOrder = new Intl.Collator("zh-CN", { numeric: true, sensitivity: "base" });
const recentSort = { key: "uploadedAt", direction: "desc" };
const fileSort = { key: "modifiedAt", direction: "desc" };

const state = {
  user: null,
  openclawEnabled: false,
  tokenUsageEnabled: false,
  openclawSubTab: "container",
  openclawStatus: null,
  openclawBusy: false,
  pendingOpenClawAction: "",
  availableTokenProviders: [],
  tokenProviderAliases: {},
  selectedTokenProvider: "",
  tokenUsageData: null,
  tokenUsageRequest: 0,
  users: [],
  usersTab: "accounts",
  auditOffset: 0,
  auditNextOffset: 0,
  editingUser: null,
  deletingUsername: "",
  currentPath: "",
  entries: [],
  recentNext: "",
  recentRequest: 0,
  uploadTarget: "",
  pickerPath: "",
  pickerPurpose: "upload",
  selectedPaths: new Set(),
  view: "uploads",
  transferRoute: "checking",
  previewEntry: null,
  downloadTasks: [],
  downloadHistory: [],
  downloadCenterTab: "active",
};

let nextDownloadTaskID = 1;
let operationAuditRequestID = 0;

const uploadQueue = new UploadQueue();
const elements = {
  root: document.documentElement,
  loginScreen: document.querySelector("#login-screen"),
  loginForm: document.querySelector("#login-form"),
  loginError: document.querySelector("#login-error"),
  usernameInput: document.querySelector("#username-input"),
  passwordInput: document.querySelector("#password-input"),
  loginPasswordToggle: document.querySelector("#login-password-toggle"),
  appShell: document.querySelector("#app-shell"),
  transferStatus: document.querySelector("#transfer-status"),
  transferStatusText: document.querySelector("#transfer-status-text"),
  currentUserBadge: document.querySelector("#current-user-badge"),
  downloadCenterButton: document.querySelector("#download-center-button"),
  downloadCenterBadge: document.querySelector("#download-center-badge"),
  logoutButton: document.querySelector("#logout-button"),
  themeButton: document.querySelector("#theme-button"),
  searchWrap: document.querySelector("#search-wrap"),
  searchInput: document.querySelector("#search-input"),
  breadcrumbs: document.querySelector("#breadcrumbs"),
  entryCount: document.querySelector("#entry-count"),
  fileList: document.querySelector("#file-list"),
  filesEmpty: document.querySelector("#files-empty"),
  filesLoading: document.querySelector("#files-loading"),
  newFolderButton: document.querySelector("#new-folder-button"),
  filesUploadButton: document.querySelector("#files-upload-button"),
  refreshFilesButton: document.querySelector("#refresh-files-button"),
  selectAllCheckbox: document.querySelector("#select-all-checkbox"),
  selectionBar: document.querySelector("#selection-bar"),
  selectionCount: document.querySelector("#selection-count"),
  selectionToggleAll: document.querySelector("#selection-toggle-all"),
  selectionDownload: document.querySelector("#selection-download"),
  selectionRename: document.querySelector("#selection-rename"),
  selectionExtract: document.querySelector("#selection-extract"),
  selectionMove: document.querySelector("#selection-move"),
  selectionDelete: document.querySelector("#selection-delete"),
  selectionClear: document.querySelector("#selection-clear"),
  uploadTargetPath: document.querySelector("#upload-target-path"),
  iosUploadNotice: document.querySelector("#ios-upload-notice"),
  chooseTargetButton: document.querySelector("#choose-target-button"),
  filePicker: document.querySelector("#file-picker"),
  dropzone: document.querySelector("#dropzone"),
  uploadList: document.querySelector("#upload-list"),
  uploadsEmpty: document.querySelector("#uploads-empty"),
  clearCompletedButton: document.querySelector("#clear-completed-button"),
  recentList: document.querySelector("#recent-list"),
  recentEmpty: document.querySelector("#recent-empty"),
  recentMore: document.querySelector("#recent-more"),
  recentLoading: document.querySelector("#recent-loading"),
  refreshRecentButton: document.querySelector("#refresh-recent-button"),
  usersList: document.querySelector("#users-list"),
  usersEmpty: document.querySelector("#users-empty"),
  usersLoading: document.querySelector("#users-loading"),
  usersSubnav: document.querySelector("#users-subnav"),
  refreshUsersButton: document.querySelector("#refresh-users-button"),
  newUserButton: document.querySelector("#new-user-button"),
  rateLimitForm: document.querySelector("#rate-limit-form"),
  externalDownloadLimitInput: document.querySelector("#external-download-limit-input"),
  saveRateLimitButton: document.querySelector("#save-rate-limit-button"),
  userDialog: document.querySelector("#user-dialog"),
  userForm: document.querySelector("#user-form"),
  userDialogTitle: document.querySelector("#user-dialog-title"),
  userUsernameInput: document.querySelector("#user-username-input"),
  userPasswordLabel: document.querySelector("#user-password-label"),
  userPasswordInput: document.querySelector("#user-password-input"),
  userRoleSelect: document.querySelector("#user-role-select"),
  userRootField: document.querySelector("#user-root-field"),
  userRootInput: document.querySelector("#user-root-input"),
  userPickRootButton: document.querySelector("#user-pick-root-button"),
  userOpenClawField: document.querySelector("#user-openclaw-field"),
  userOpenClawCheckbox: document.querySelector("#user-openclaw-checkbox"),
  userTokenProvidersField: document.querySelector("#user-token-providers-field"),
  userTokenProvidersList: document.querySelector("#user-token-providers-list"),
  userDisabledField: document.querySelector("#user-disabled-field"),
  userDisabledCheckbox: document.querySelector("#user-disabled-checkbox"),
  userFormError: document.querySelector("#user-form-error"),
  userSubmitButton: document.querySelector("#user-submit-button"),
  deleteUserDialog: document.querySelector("#delete-user-dialog"),
  deleteUserSummary: document.querySelector("#delete-user-summary"),
  confirmDeleteUserButton: document.querySelector("#confirm-delete-user-button"),
  openclawViewTitle: document.querySelector("#openclaw-view-title"),
  openclawViewSubtitle: document.querySelector("#openclaw-view-subtitle"),
  openclawSubnav: document.querySelector("#openclaw-subnav"),
  openclawContainerPanel: document.querySelector("#openclaw-container-panel"),
  openclawUsagePanel: document.querySelector("#openclaw-usage-panel"),
  editTokenAliasesButton: document.querySelector("#edit-token-aliases-button"),
  refreshOpenClawButton: document.querySelector("#refresh-openclaw-button"),
  openclawCard: document.querySelector("#openclaw-card"),
  openclawStatusText: document.querySelector("#openclaw-status-text"),
  openclawContainerName: document.querySelector("#openclaw-container-name"),
  openclawImageName: document.querySelector("#openclaw-image-name"),
  openclawSwitchLabel: document.querySelector("#openclaw-switch-label"),
  openclawPowerSwitch: document.querySelector("#openclaw-power-switch"),
  openclawRestartButton: document.querySelector("#openclaw-restart-button"),
  openclawError: document.querySelector("#openclaw-error"),
  openclawHealthValue: document.querySelector("#openclaw-health-value"),
  openclawUptimeValue: document.querySelector("#openclaw-uptime-value"),
  openclawCpuLabel: document.querySelector("#openclaw-cpu-label"),
  openclawCpuValue: document.querySelector("#openclaw-cpu-value"),
  openclawMemoryLabel: document.querySelector("#openclaw-memory-label"),
  openclawMemoryValue: document.querySelector("#openclaw-memory-value"),
  openclawUpdatedAt: document.querySelector("#openclaw-updated-at"),
  tokenOverview: document.querySelector("#token-overview"),
  tokenRanking: document.querySelector("#token-ranking"),
  tokenRankBy: document.querySelector("#token-rank-by"),
  tokenMetrics: document.querySelector(".token-metrics"),
  tokenDailyPanel: document.querySelector("#token-daily-list").closest("section"),
  tokenProviderTabs: document.querySelector("#token-provider-tabs"),
  tokenUsageError: document.querySelector("#token-usage-error"),
  tokenQuotaCard: document.querySelector("#token-quota-card"),
  tokenStatusText: document.querySelector("#token-status-text"),
  tokenPlanBadge: document.querySelector("#token-plan-badge"),
  tokenProviderName: document.querySelector("#token-provider-name"),
  tokenQuotaMeta: document.querySelector("#token-quota-meta"),
  tokenQuotaBalanceLabel: document.querySelector("#token-quota-balance-label"),
  tokenQuotaRemaining: document.querySelector("#token-quota-remaining"),
  tokenQuotaDetail: document.querySelector("#token-quota-detail"),
  tokenQuotaProgress: document.querySelector("#token-quota-progress"),
  tokenQuotaFill: document.querySelector("#token-quota-fill"),
  tokenSubWindows: document.querySelector("#token-sub-windows"),
  tokenMetric1Label: document.querySelector("#token-metric-1-label"),
  tokenMetric2Label: document.querySelector("#token-metric-2-label"),
  tokenMetric3Label: document.querySelector("#token-metric-3-label"),
  tokenMetric4Label: document.querySelector("#token-metric-4-label"),
  tokenTodayTokens: document.querySelector("#token-today-tokens"),
  tokenTodayTokensSub: document.querySelector("#token-today-tokens-sub"),
  tokenTodayCost: document.querySelector("#token-today-cost"),
  tokenTodayRequests: document.querySelector("#token-today-requests"),
  tokenTotalTokens: document.querySelector("#token-total-tokens"),
  tokenTotalTokensSub: document.querySelector("#token-total-tokens-sub"),
  tokenTotalCost: document.querySelector("#token-total-cost"),
  tokenTotalRequests: document.querySelector("#token-total-requests"),
  tokenDailyCount: document.querySelector("#token-daily-count"),
  tokenDailyList: document.querySelector("#token-daily-list"),
  tokenUsageUpdatedAt: document.querySelector("#token-usage-updated-at"),
  tokenAliasDialog: document.querySelector("#token-alias-dialog"),
  tokenAliasForm: document.querySelector("#token-alias-form"),
  tokenAliasList: document.querySelector("#token-alias-list"),
  tokenAliasError: document.querySelector("#token-alias-error"),
  tokenAliasSubmitButton: document.querySelector("#token-alias-submit-button"),
  openclawConfirmDialog: document.querySelector("#openclaw-confirm-dialog"),
  openclawConfirmTitle: document.querySelector("#openclaw-confirm-title"),
  openclawConfirmSubtitle: document.querySelector("#openclaw-confirm-subtitle"),
  openclawConfirmSummary: document.querySelector("#openclaw-confirm-summary"),
  openclawConfirmWarning: document.querySelector("#openclaw-confirm-warning"),
  openclawConfirmButton: document.querySelector("#openclaw-confirm-button"),
  previewDialog: document.querySelector("#preview-dialog"),
  previewTitle: document.querySelector("#preview-title"),
  previewMeta: document.querySelector("#preview-meta"),
  previewDownload: document.querySelector("#preview-download"),
  previewContent: document.querySelector("#preview-content"),
  folderDialog: document.querySelector("#folder-dialog"),
  folderForm: document.querySelector("#folder-form"),
  folderNameInput: document.querySelector("#folder-name-input"),
  folderError: document.querySelector("#folder-error"),
  renameDialog: document.querySelector("#rename-dialog"),
  renameForm: document.querySelector("#rename-form"),
  renameInput: document.querySelector("#rename-input"),
  renameError: document.querySelector("#rename-error"),
  confirmRenameButton: document.querySelector("#confirm-rename-button"),
  pickerDialog: document.querySelector("#folder-picker-dialog"),
  pickerTitle: document.querySelector("#picker-title"),
  pickerCurrentPath: document.querySelector("#picker-current-path"),
  pickerList: document.querySelector("#picker-list"),
  pickerUpButton: document.querySelector("#picker-up-button"),
  pickerConfirmButton: document.querySelector("#picker-confirm-button"),
  deleteDialog: document.querySelector("#delete-dialog"),
  deleteSummary: document.querySelector("#delete-summary"),
  confirmDeleteButton: document.querySelector("#confirm-delete-button"),
  downloadCenterDialog: document.querySelector("#download-center-dialog"),
  downloadCenterTabs: document.querySelector("#download-center-tabs"),
  dlTabActiveCount: document.querySelector("#dl-tab-active-count"),
  dlTabHistoryCount: document.querySelector("#dl-tab-history-count"),
  downloadActivePanel: document.querySelector("#download-active-panel"),
  downloadActiveList: document.querySelector("#download-active-list"),
  downloadActiveEmpty: document.querySelector("#download-active-empty"),
  downloadHistoryPanel: document.querySelector("#download-history-panel"),
  downloadHistoryList: document.querySelector("#download-history-list"),
  downloadHistoryEmpty: document.querySelector("#download-history-empty"),
  downloadClearFinishedButton: document.querySelector("#download-clear-finished-button"),
  downloadClearHistoryButton: document.querySelector("#download-clear-history-button"),
  pwaUpdateBanner: document.querySelector("#pwa-update-banner"),
  pwaUpdateTitle: document.querySelector("#pwa-update-title"),
  pwaUpdateApply: document.querySelector("#pwa-update-apply"),
  pwaUpdateDismiss: document.querySelector("#pwa-update-dismiss"),
  toast: document.querySelector("#toast"),
  toastTitle: document.querySelector("#toast-title"),
  toastMessage: document.querySelector("#toast-message"),
};

let toastTimer;
let openclawPollTimer = 0;
let transferRouteCheckID = 0;
let transferDiscovery = null;
let lastTransferRouteCheck = 0;
let swRegistration = null;
let waitingServiceWorker = null;
let initialAppVersion = "";
let initialReleaseVersion = "";
let lastVersionCheckAt = 0;
let pwaUpdateDismissed = false;
let pwaReloading = false;
let uploadWakeLock = null;

const recentObserver = "IntersectionObserver" in window
  ? new IntersectionObserver(([entry]) => {
      if (entry.isIntersecting && state.view === "recent" && state.recentNext &&
          !elements.recentMore.hidden && !elements.recentMore.dataset.retry) {
        void loadRecentPage(state.recentNext);
      }
    }, { rootMargin: "0px 0px 280px" })
  : null;

initialize();

async function initialize() {
  initializeTheme();
  loadDownloadHistory();
  renderDownloadCenter();
  elements.iosUploadNotice.hidden = !uploadQueue.requiresForeground;
  bindEvents();
  registerServiceWorker();

  try {
    const currentSession = await session();
    if (currentSession?.appVersion) {
      applyReleaseVersion(currentSession.appVersion);
    }
    if (currentSession.authRequired && !currentSession.authenticated) {
      showLogin();
      return;
    }
    await enterApplication(
      currentSession.user || null,
      Boolean(currentSession.openclawEnabled),
      Boolean(currentSession.tokenUsageEnabled),
    );
  } catch (error) {
    showLogin(error?.message || "无法连接服务器");
  }
}

function refreshCurrentView() {
  switch (state.view) {
    case "files": return loadDirectory(state.currentPath);
    case "recent": return refreshRecent();
    case "users": return refreshUsersView();
    case "openclaw": return handleOpenClawRefresh();
    case "uploads": return detectTransferRoute();
  }
}

function bindStandaloneGestures() {
  if (!navigator.standalone && !matchMedia("(display-mode: standalone)").matches) return;
  elements.root.classList.add("standalone-gestures");
  const indicator = document.querySelector("#pull-refresh");
  const content = indicator.closest("main");
  const label = indicator.querySelector("span");
  const threshold = 80;
  const holdDistance = 48;
  let gesture = null;
  let refreshing = false;

  function moveContent(distance, phase) {
    content.classList.toggle("is-pulling", phase === "pull" || phase === "ready");
    content.style.transform = distance ? `translate3d(0, ${distance}px, 0)` : "";
    indicator.style.transform = `translate(-50%, ${-distance / 2}px)`;
    indicator.style.opacity = Math.min(1, Math.max(0, (distance - 8) / 26));
    if (indicator.dataset.phase !== phase) {
      indicator.dataset.phase = phase;
      label.textContent = { pull: "下拉刷新", ready: "松开刷新", loading: "正在刷新…" }[phase] || "";
    }
  }

  function reset() {
    if (gesture?.axis === "y") moveContent(0, "");
    gesture = null;
  }

  document.body.addEventListener("touchstart", (event) => {
    reset();
    if (elements.appShell.hidden || event.touches.length !== 1 ||
        document.querySelector("dialog[open]") || window.getSelection()?.isCollapsed === false ||
        event.target.closest("input, select, textarea, [contenteditable], nav, .breadcrumbs, .selection-bar")) return;
    const { clientX: x, clientY: y } = event.touches[0];
    if (x < 28 || x > window.innerWidth - 28) return;

    const ranking = event.target.closest("#token-ranking");
    const canPull = !refreshing && window.scrollY <= 0 &&
      !(ranking?.scrollTop > 0) && !state.selectedPaths.size;
    let tabs = null;
    if (state.view === "openclaw" && !state.openclawBusy) {
      if (event.target.closest("#token-provider-tabs")) tabs = elements.tokenProviderTabs;
      else if (!elements.openclawSubnav.hidden) tabs = elements.openclawSubnav;
    } else if (state.view === "users" && isAdmin()) {
      tabs = elements.usersSubnav;
    }
    if (canPull || tabs) gesture = { x, y, canPull, tabs, view: state.view, axis: "" };
  }, { passive: true });

  document.body.addEventListener("touchmove", (event) => {
    if (!gesture) return;
    if (event.touches.length !== 1 || !event.cancelable) return reset();
    const dx = Math.abs(event.touches[0].clientX - gesture.x);
    const dy = event.touches[0].clientY - gesture.y;
    if (!gesture.axis) {
      if (Math.max(dx, Math.abs(dy)) < 6) return;
      if (gesture.tabs && dx > 1.6 * Math.abs(dy)) gesture.axis = "x";
      else if (gesture.canPull && dy > 1.6 * dx) gesture.axis = "y";
      else return reset();
    }
    event.preventDefault();
    if (gesture.axis === "y") {
      // Follow the finger closely at first, then gradually resist longer pulls.
      const distance = 112 * (1 - Math.exp(-Math.max(0, dy) / 112));
      moveContent(distance, dy >= threshold ? "ready" : "pull");
    }
  }, { passive: false });

  document.body.addEventListener("touchcancel", reset);
  document.body.addEventListener("touchend", async (event) => {
    const start = gesture;
    if (!start?.axis || start.view !== state.view || elements.appShell.hidden) return reset();
    gesture = null;
    const dx = event.changedTouches[0].clientX - start.x;
    const dy = event.changedTouches[0].clientY - start.y;
    if (start.axis === "x") {
      if (Math.abs(dx) < 54 || Math.abs(dx) < 1.5 * Math.abs(dy)) return;
      const active = start.tabs.querySelector(".active");
      const next = dx < 0 ? active?.nextElementSibling : active?.previousElementSibling;
      if (next) {
        next.click();
        window.scrollTo(0, 0);
      }
      return;
    }
    if (dy < threshold || dy < 1.5 * Math.abs(dx)) return moveContent(0, "");
    refreshing = true;
    moveContent(holdDistance, "loading");
    try {
      await Promise.all([refreshCurrentView(), new Promise(resolve => setTimeout(resolve, 400))]);
    } finally {
      refreshing = false;
      moveContent(0, "");
    }
  });
}

function bindEvents() {
  bindStandaloneGestures();
  bindFileSort("#files-view", "clawfiles-file-sort", fileSort, sortAndRenderFiles);
  bindFileSort("#recent-view", "clawfiles-recent-sort", recentSort, refreshRecent);
  elements.recentMore.addEventListener("click", () => loadRecentPage(state.recentNext));
  recentObserver?.observe(elements.recentMore);
  elements.pwaUpdateApply?.addEventListener("click", applyPWAUpdate);
  elements.pwaUpdateDismiss?.addEventListener("click", () => {
    pwaUpdateDismissed = true;
    elements.pwaUpdateBanner.hidden = true;
  });
  elements.loginForm.addEventListener("submit", handleLogin);
  elements.loginPasswordToggle?.addEventListener("click", () => {
    const showing = elements.passwordInput.type === "text";
    elements.passwordInput.type = showing ? "password" : "text";
    elements.loginPasswordToggle.setAttribute("aria-label", showing ? "显示密码" : "隐藏密码");
    const openIcon = elements.loginPasswordToggle.querySelector(".eye-open");
    const closedIcon = elements.loginPasswordToggle.querySelector(".eye-closed");
    if (openIcon) openIcon.hidden = !showing;
    if (closedIcon) closedIcon.hidden = showing;
    elements.passwordInput.focus();
  });
  elements.logoutButton.addEventListener("click", handleLogout);
  elements.themeButton.addEventListener("click", toggleTheme);
  elements.searchInput.addEventListener("input", renderFiles);
  elements.newFolderButton.addEventListener("click", openFolderDialog);
  elements.filesUploadButton.addEventListener("click", () => {
    setUploadTarget(state.currentPath);
    switchView("uploads");
    elements.filePicker.click();
  });
  elements.refreshFilesButton.addEventListener("click", () => loadDirectory(state.currentPath));
  elements.refreshRecentButton.addEventListener("click", refreshRecent);
  elements.refreshUsersButton.addEventListener("click", refreshUsersView);
  elements.usersSubnav.addEventListener("click", (event) => {
    const button = event.target.closest("[data-users-tab]");
    if (button && isAdmin()) switchUsersTab(button.dataset.usersTab);
  });
  const auditForm = document.querySelector("#download-audit-filters");
  auditForm.addEventListener("submit", (event) => {
    event.preventDefault();
    state.auditOffset = 0;
    void refreshOperationAudit();
  });
  auditForm.addEventListener("reset", () => {
    state.auditOffset = 0;
    setTimeout(() => void refreshOperationAudit(), 0);
  });
  document.querySelector("#download-audit-prev").addEventListener("click", () => {
    state.auditOffset = Math.max(0, state.auditOffset - 50);
    void refreshOperationAudit();
  });
  document.querySelector("#download-audit-next").addEventListener("click", () => {
    state.auditOffset = state.auditNextOffset;
    void refreshOperationAudit();
  });
  elements.rateLimitForm?.addEventListener("submit", handleSaveRateLimit);
  elements.newUserButton.addEventListener("click", openCreateUserDialog);
  elements.usersList.addEventListener("click", handleUserAction);
  elements.userForm.addEventListener("submit", handleSaveUser);
  elements.userRoleSelect.addEventListener("change", syncUserRoleFields);
  elements.userPickRootButton.addEventListener("click", openUserRootPicker);
  elements.confirmDeleteUserButton.addEventListener("click", confirmDeleteUser);
  elements.editTokenAliasesButton.addEventListener("click", openTokenAliasDialog);
  elements.tokenAliasForm.addEventListener("submit", handleSaveTokenAliases);
  elements.refreshOpenClawButton.addEventListener("click", handleOpenClawRefresh);
  elements.openclawSubnav.addEventListener("click", handleOpenClawSubTabClick);
  elements.tokenProviderTabs.addEventListener("click", handleTokenProviderClick);
  elements.tokenRanking.addEventListener("click", handleTokenProviderClick);
  elements.tokenRankBy.addEventListener("change", () => renderTokenOverview(state.tokenUsageData));
  elements.openclawPowerSwitch.addEventListener("change", handleOpenClawSwitch);
  elements.openclawRestartButton.addEventListener("click", handleOpenClawRestart);
  elements.openclawConfirmButton.addEventListener("click", confirmOpenClawAction);
  elements.chooseTargetButton.addEventListener("click", openFolderPicker);
  elements.filePicker.addEventListener("change", () => {
    addSelectedFiles(elements.filePicker.files);
    elements.filePicker.value = "";
  });
  elements.clearCompletedButton.addEventListener("click", () => uploadQueue.clearCompleted());
  elements.folderForm.addEventListener("submit", handleCreateFolder);
  elements.pickerUpButton.addEventListener("click", pickerGoUp);
  elements.pickerConfirmButton.addEventListener("click", confirmPickerPath);
  elements.fileList.addEventListener("click", handleFileAction);
  elements.fileList.addEventListener("change", handleSelectionChange);
  elements.recentList.addEventListener("click", handleFileAction);
  elements.uploadList.addEventListener("click", handleUploadAction);
  elements.breadcrumbs.addEventListener("click", handleBreadcrumbClick);
  elements.pickerList.addEventListener("click", handlePickerClick);
  elements.selectAllCheckbox.addEventListener("change", toggleVisibleSelection);
  elements.selectionToggleAll?.addEventListener("click", toggleVisibleSelection);
  elements.selectionDownload.addEventListener("click", downloadSelected);
  elements.selectionRename.addEventListener("click", openRenameDialog);
  elements.selectionExtract.addEventListener("click", extractSelected);
  elements.selectionMove.addEventListener("click", openMovePicker);
  elements.selectionDelete.addEventListener("click", openDeleteDialog);
  elements.selectionClear.addEventListener("click", clearSelection);
  elements.confirmDeleteButton.addEventListener("click", confirmDeleteSelection);
  elements.renameForm.addEventListener("submit", handleRenameSelection);
  elements.previewDownload.addEventListener("click", () => {
    const entry = state.previewEntry;
    if (!entry) return;
    elements.previewDialog.close();
    startDownload(entry);
  });
  elements.downloadCenterButton?.addEventListener("click", () => openDownloadCenter());
  elements.downloadCenterTabs?.addEventListener("click", handleDownloadCenterTabClick);
  elements.downloadActiveList?.addEventListener("click", handleDownloadTaskAction);
  elements.downloadHistoryList?.addEventListener("click", handleDownloadHistoryAction);
  elements.downloadClearFinishedButton?.addEventListener("click", clearFinishedDownloads);
  elements.downloadClearHistoryButton?.addEventListener("click", clearDownloadHistory);

  document.querySelectorAll("[data-view]").forEach((button) => {
    button.addEventListener("click", () => switchView(button.dataset.view));
  });
  document.querySelectorAll("[data-close-dialog]").forEach((button) => {
    button.addEventListener("click", () => closeDialog(button.dataset.closeDialog));
  });

  elements.previewDialog.addEventListener("close", clearPreview);
  window.addEventListener("clawfiles:auth-required", () => {
    if (!elements.appShell.hidden) showLogin("登录状态已失效");
  });
  window.addEventListener("hashchange", () => {
    const requested = location.hash.replace(/^#/, "");
    if (allowedViews().includes(requested)) {
      switchView(requested, false);
    }
  });

  for (const eventName of ["dragenter", "dragover"]) {
    elements.dropzone.addEventListener(eventName, (event) => {
      event.preventDefault();
      elements.dropzone.classList.add("dragging");
    });
  }
  for (const eventName of ["dragleave", "drop"]) {
    elements.dropzone.addEventListener(eventName, (event) => {
      event.preventDefault();
      elements.dropzone.classList.remove("dragging");
    });
  }
  elements.dropzone.addEventListener("drop", (event) => addSelectedFiles(event.dataTransfer.files));

  uploadQueue.addEventListener("change", () => {
    renderUploads();
    void syncUploadWakeLock();
  });
  uploadQueue.addEventListener("routechange", (event) => {
    transferRouteCheckID++;
    renderTransferStatus(event.detail?.route);
  });
  uploadQueue.addEventListener("complete", (event) => {
    const file = event.detail.result;
    showToast("上传完成", file?.name || event.detail.file.name);
    if (state.view === "recent") refreshRecent();
    const uploadedParent = normalizePath(file?.path).split("/").slice(0, -1).join("/");
    if (uploadedParent === normalizePath(state.currentPath)) {
      loadDirectory(state.currentPath);
    }
  });
  window.addEventListener("online", detectTransferRoute);
  window.addEventListener("pageshow", () => {
    if (Date.now() - lastTransferRouteCheck > 30_000) detectTransferRoute();
  });
  navigator.connection?.addEventListener("change", detectTransferRoute);
  window.setInterval(() => {
    if (
      document.visibilityState === "visible" &&
      !elements.appShell.hidden &&
      Date.now() - lastTransferRouteCheck > 60_000
    ) {
      detectTransferRoute();
    }
  }, 60_000);
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "hidden") {
      stopOpenClawPolling();
      void releaseUploadWakeLock();
      return;
    }
    if (state.view === "openclaw" && state.openclawSubTab === "container" && canControlOpenClaw()) {
      startOpenClawPolling();
    }
    const resumedUploads = uploadQueue.resumeAfterBackground();
    if (resumedUploads > 0) {
      showToast("继续上传", `${resumedUploads} 个任务已从服务器进度继续`);
    }
    void syncUploadWakeLock();
    if (
      document.visibilityState === "visible" &&
      Date.now() - lastTransferRouteCheck > 30_000
    ) {
      detectTransferRoute();
    }
  });
  navigator.serviceWorker?.addEventListener("message", (event) => {
    if (event.data?.type === "clawfiles:transfer-route") {
      transferRouteCheckID++;
      renderTransferStatus(event.data.route);
    }
  });
}

async function handleLogin(event) {
  event.preventDefault();
  elements.loginError.textContent = "";
  const submitButton = elements.loginForm.querySelector('button[type="submit"]');
  submitButton.disabled = true;
  try {
    const username = elements.usernameInput.value.trim();
    const result = await login(username, elements.passwordInput.value);
    if (!result?.authenticated) throw new Error("未能确认登录状态，请重试");
    elements.passwordInput.value = "";
    await enterApplication(
      result?.user || null,
      Boolean(result?.openclawEnabled),
      Boolean(result?.tokenUsageEnabled),
    );
  } catch (error) {
    elements.loginError.textContent = error?.message || "登录失败";
    elements.passwordInput.select();
  } finally {
    submitButton.disabled = false;
  }
}

async function handleLogout() {
  stopOpenClawPolling();
  try {
    await logout();
  } finally {
    showLogin();
  }
}

function isAdmin() {
  return state.user?.role === "admin";
}

function canControlOpenClaw() {
  return Boolean(state.openclawEnabled);
}

function canViewTokenUsage() {
  return Boolean(state.tokenUsageEnabled);
}

function canAccessOpenClawView() {
  return canControlOpenClaw() || canViewTokenUsage();
}

function allowedViews() {
  const views = ["files", "uploads", "recent"];
  if (canAccessOpenClawView()) views.push("openclaw");
  if (isAdmin()) views.push("users");
  return views;
}

function applyUserState(user, openclawEnabled = false, tokenUsageEnabled = false) {
  state.user = user || null;
  state.openclawEnabled = Boolean(openclawEnabled);
  state.tokenUsageEnabled = Boolean(tokenUsageEnabled);
  const admin = isAdmin();
  const openclawHub = canAccessOpenClawView();
  document.querySelectorAll("[data-admin-only]").forEach((node) => {
    node.hidden = !admin;
  });
  document.querySelectorAll("[data-openclaw-only]").forEach((node) => {
    node.hidden = !openclawHub;
  });
  if (state.openclawEnabled && !state.tokenUsageEnabled) {
    state.openclawSubTab = "container";
  } else if (!state.openclawEnabled && state.tokenUsageEnabled) {
    state.openclawSubTab = "usage";
  }
  if (state.user?.username) {
    elements.currentUserBadge.textContent = state.user.username;
    elements.currentUserBadge.title = state.user.serverRootPath
      ? `当前用户: ${state.user.username}\n根目录: ${state.user.serverRootPath}`
      : `当前用户: ${state.user.username}`;
    elements.currentUserBadge.hidden = false;
  } else {
    elements.currentUserBadge.textContent = "";
    elements.currentUserBadge.hidden = true;
  }
}

async function enterApplication(user = null, openclawEnabled = false, tokenUsageEnabled = false) {
  applyUserState(user, openclawEnabled, tokenUsageEnabled);
  loadDownloadHistory();
  renderDownloadCenter();
  state.currentPath = "";
  state.uploadTarget = "";
  state.selectedPaths.clear();
  elements.loginScreen.hidden = true;
  elements.appShell.hidden = false;
  void detectTransferRoute();
  const requestedView = location.hash.replace(/^#/, "");
  const initialView = allowedViews().includes(requestedView)
    ? requestedView
    : "uploads";
  setUploadTarget(state.uploadTarget);
  await loadDirectory(state.currentPath);
  switchView(initialView);
}

async function detectTransferRoute() {
  // pageshow and network events can fire before session() completes.
  if (elements.appShell.hidden || transferDiscovery) return;
  const checkID = ++transferRouteCheckID;
  if (state.transferRoute === "checking") {
    renderTransferStatus("checking");
  }

  let transfer;
  const controller = new AbortController();
  transferDiscovery = controller;
  try {
    const timeout = setTimeout(
      () => controller.abort(),
      TRANSFER_DISCOVERY_TIMEOUT,
    );
    try {
      transfer = await loadTransferStatus({ signal: controller.signal });
    } finally {
      clearTimeout(timeout);
    }
  } catch {
    if (checkID === transferRouteCheckID) renderTransferStatus("stable");
    return;
  } finally {
    if (transferDiscovery === controller) transferDiscovery = null;
  }
  if (checkID !== transferRouteCheckID) return;

  const lanOrigin = transfer.lanBaseUrl || "";
  const stunOrigin = transfer.stunBaseUrl || transfer.baseUrl || "";
  let route = "stable";
  const lanAvailable = lanOrigin &&
    await probeRoute(lanOrigin, LAN_STATUS_TIMEOUT);
  if (lanAvailable) {
    route = "lan";
  } else if (stunOrigin && await probeRoute(stunOrigin, STUN_STATUS_TIMEOUT)) {
    route = "stun";
  }
  if (checkID === transferRouteCheckID) renderTransferStatus(route);
  if (checkID === transferRouteCheckID && lanOrigin && !lanAvailable) {
    void recoverLANRoute(lanOrigin, checkID);
  }
}

async function recoverLANRoute(origin, checkID) {
  const available = await probeRoute(origin, LAN_RECOVERY_TIMEOUT);
  if (available && checkID === transferRouteCheckID) {
    renderTransferStatus("lan");
  }
}

async function probeRoute(origin, timeoutMilliseconds) {
  const controller = new AbortController();
  const timeout = setTimeout(() => controller.abort(), timeoutMilliseconds);
  try {
    await probeTransferEndpoint(origin, controller.signal);
    return true;
  } catch {
    return false;
  } finally {
    clearTimeout(timeout);
  }
}

function renderTransferStatus(route) {
  const states = {
    checking: {
      label: "检测中",
      title: "正在检测局域网和 STUN 通道",
    },
    lan: {
      label: "局域网在线",
      title: "上传和下载优先使用局域网",
    },
    stun: {
      label: "STUN 通道在线",
      title: "局域网不可用，当前优先使用 STUN 通道",
    },
    stable: {
      label: "中转在线",
      title: "局域网和 STUN 不可用，当前使用中转通道",
    },
  };
  const nextRoute = states[route] ? route : "stable";
  const next = states[nextRoute];
  state.transferRoute = nextRoute;
  lastTransferRouteCheck = Date.now();
  elements.transferStatus.dataset.route = nextRoute;
  elements.transferStatusText.textContent = next.label;
  elements.transferStatus.title = next.title;
  elements.transferStatus.setAttribute("aria-label", next.title);
}

function showLogin(message = "") {
  transferRouteCheckID++;
  transferDiscovery?.abort();
  transferDiscovery = null;
  stopOpenClawPolling();
  applyUserState(null, false, false);
  state.currentPath = "";
  state.uploadTarget = "";
  state.entries = [];
  state.recentRequest++;
  state.recentNext = "";
  elements.recentList.replaceChildren();
  state.users = [];
  operationAuditRequestID++;
  state.usersTab = "accounts";
  state.auditOffset = 0;
  state.auditNextOffset = 0;
  document.querySelector("#download-audit-list").replaceChildren();
  document.querySelector("#download-audit-filters").reset();
  for (const task of state.downloadTasks) {
    task.status = "cancelled";
    task.controller?.abort();
  }
  state.downloadTasks = [];
  state.downloadHistory = [];
  renderDownloadCenter();
  state.availableTokenProviders = [];
  state.tokenProviderAliases = {};
  state.selectedTokenProvider = "";
  state.tokenUsageRequest++;
  state.tokenUsageData = null;
  elements.tokenProviderTabs.innerHTML = "";
  elements.tokenOverview.hidden = true;
  elements.tokenRanking.innerHTML = "";
  elements.tokenUsageUpdatedAt.textContent = "";
  elements.tokenQuotaCard.hidden = elements.tokenMetrics.hidden = elements.tokenDailyPanel.hidden = true;
  state.openclawStatus = null;
  state.selectedPaths.clear();
  elements.appShell.hidden = true;
  elements.loginScreen.hidden = false;
  elements.loginError.textContent = message;
  elements.usernameInput.value = "";
  elements.passwordInput.value = "";
  queueMicrotask(() => elements.usernameInput.focus());
}

function switchView(view, updateHash = true) {
  if (!allowedViews().includes(view)) {
    view = "uploads";
  }
  if (view !== "files" && state.selectedPaths.size > 0) {
    clearSelection();
  }
  state.view = view;
  document.querySelectorAll("[data-view-panel]").forEach((panel) => {
    panel.classList.toggle("active", panel.dataset.viewPanel === view);
  });
  document.querySelectorAll("[data-view]").forEach((button) => {
    button.classList.toggle("active", button.dataset.view === view);
  });
  elements.searchWrap.hidden = view !== "files";
  if (updateHash && location.hash !== `#${view}`) {
    history.replaceState(null, "", `#${view}`);
  }
  if (view === "recent") refreshRecent();
  if (view === "users") switchUsersTab(state.usersTab);
  if (view === "openclaw") {
    syncOpenClawSubView(true);
  } else {
    stopOpenClawPolling();
  }
}

async function loadDirectory(path) {
  elements.filesLoading.hidden = false;
  elements.filesEmpty.hidden = true;
  elements.fileList.replaceChildren();
  try {
    const response = await listFiles(path);
    state.currentPath = response.path;
    state.entries = response.entries;
    state.selectedPaths.clear();
    renderBreadcrumbs();
    sortAndRenderFiles();
  } catch (error) {
    showToast("无法读取目录", error?.message || "请求失败");
  } finally {
    elements.filesLoading.hidden = true;
  }
}

function renderBreadcrumbs() {
  const fragments = [];
  const segments = state.currentPath.split("/").filter(Boolean);
  fragments.push(`
    <button class="breadcrumb-button breadcrumb-root" type="button" data-path=""
      ${segments.length === 0 ? 'aria-current="page"' : ""}>
      <svg viewBox="0 0 24 24" aria-hidden="true">
        <path d="M3.5 7.5h6l1.7 2H20.5v8.75A1.75 1.75 0 0 1 18.75 20H5.25A1.75 1.75 0 0 1 3.5 18.25V7.5Z"/>
        <path d="M3.5 7.5V5.75A1.75 1.75 0 0 1 5.25 4h4l2 2.25h7.5"/>
      </svg>
      <span>根目录</span>
    </button>`);
  let current = "";
  segments.forEach((segment, index) => {
    current = current ? `${current}/${segment}` : segment;
    fragments.push('<span class="breadcrumb-separator" aria-hidden="true">/</span>');
    fragments.push(
      `<button class="breadcrumb-button" type="button" data-path="${escapeHTML(current)}"
        ${index === segments.length - 1 ? 'aria-current="page"' : ""}>${escapeHTML(segment)}</button>`,
    );
  });
  elements.breadcrumbs.innerHTML = fragments.join("");
}

function bindFileSort(view, storageKey, fileSort, onChange) {
  const buttons = document.querySelectorAll(`${view} [data-file-sort]`);
  try {
    const saved = JSON.parse(localStorage.getItem(storageKey));
    if (saved && [...buttons].some(button => button.dataset.fileSort === saved.key) &&
        ["asc", "desc"].includes(saved.direction)) {
      fileSort.key = saved.key;
      fileSort.direction = saved.direction;
    }
  } catch {
    // Storage may be unavailable in private browsing.
  }

  function updateButtons() {
    buttons.forEach(button => {
      const active = button.dataset.fileSort === fileSort.key;
      const order = fileSort.direction === "asc" ? "升序" : "降序";
      button.dataset.direction = active ? fileSort.direction : "";
      button.setAttribute("aria-pressed", String(active));
      button.setAttribute("aria-label", active ? `${button.textContent}，当前${order}，点击反向排序` : `按${button.textContent}排序`);
    });
  }

  buttons.forEach(button => button.addEventListener("click", () => {
    const key = button.dataset.fileSort;
    if (key === fileSort.key) {
      fileSort.direction = fileSort.direction === "asc" ? "desc" : "asc";
    } else {
      fileSort.key = key;
      fileSort.direction = key === "name" ? "asc" : "desc";
    }
    try {
      localStorage.setItem(storageKey, JSON.stringify(fileSort));
    } catch {
      // Keep the preference in memory for this session.
    }
    updateButtons();
    onChange();
  }));
  updateButtons();
}

function sortAndRenderFiles() {
  sortFileEntries(state.entries, fileSort);
  renderFiles();
}

function sortFileEntries(entries, { key, direction }) {
  const sign = direction === "asc" ? 1 : -1;
  entries.sort((a, b) => {
    if (a.type !== b.type) return a.type === "directory" ? -1 : 1;
    if (key === "name") return sign * fileNameOrder.compare(a.name, b.name);
    // Directory metadata size does not represent the size of its contents.
    const delta = key === "size"
      ? (a.type === "directory" ? 0 : a.size - b.size)
      : Date.parse(a[key]) - Date.parse(b[key]);
    return sign * delta || fileNameOrder.compare(a.name, b.name);
  });
}

function renderFiles() {
  const entries = visibleFileEntries();

  elements.entryCount.textContent = `${entries.length} 项`;
  elements.filesEmpty.hidden = entries.length > 0;
  elements.fileList.innerHTML = entries
    .map((entry) => fileRowTemplate(entry))
    .join("");
  renderSelectionBar();
}

function fileRowTemplate(entry, recent = false) {
  const isDirectory = entry.type === "directory";
  const type = fileType(entry);
  const uploaderTag = recent && entry.uploadedBy
    ? `<span class="recent-uploader">${escapeHTML(entry.uploadedBy)}</span>`
    : "";
  const timeLabel = formatDate(recent ? entry.uploadedAt : entry.modifiedAt);
  const mobileMeta = isDirectory
    ? `文件夹，${timeLabel}`
    : `${formatBytes(entry.size)}，${timeLabel}${recent && entry.uploadedBy ? ` · ${entry.uploadedBy}` : ""}`;
  const selected = !recent && state.selectedPaths.has(entry.path);
  const selectionControl = recent
    ? ""
    : `<label class="row-selection" title="选择 ${escapeHTML(entry.name)}">
        <input type="checkbox" data-select-path="${escapeHTML(entry.path)}" ${selected ? "checked" : ""} aria-label="选择 ${escapeHTML(entry.name)}" />
        <span class="checkbox-mark" aria-hidden="true"></span>
      </label>`;
  const copyAction = `<button class="action-button quick-copy" type="button" title="复制服务器路径" aria-label="复制服务器路径" data-action="copy" data-path="${escapeHTML(entry.serverPath)}">${actionIconSVG("copy")}<span>复制路径</span></button>`;
  const directoryAction = isDirectory
    ? ` data-open-directory="${escapeHTML(entry.path)}"`
    : "";

  return `
    <article class="file-row ${selected ? "selected" : ""}"${directoryAction}>
      <div class="file-name">
        ${selectionControl}
        <div class="type-block ${escapeHTML(type.className)}" title="${escapeHTML(type.label)}" aria-hidden="true">${fileIconSVG(type.icon)}</div>
        <div class="file-name-copy">
          <button class="file-name-button" type="button"
            aria-label="${escapeHTML(isDirectory ? `打开文件夹 ${entry.name}` : `打开文件 ${entry.name}`)}"
            data-action="${isDirectory ? "open" : ((entry.preview || entry.previewTooLarge) ? "preview" : "download")}"
            data-path="${escapeHTML(entry.path)}"
            data-entry="${encodeEntry(entry)}">
            <strong>${escapeHTML(entry.name)}</strong>${uploaderTag}
          </button>
          <span class="file-mobile-meta">${escapeHTML(mobileMeta)}</span>
        </div>
      </div>
      <div class="file-size">${isDirectory ? "文件夹" : formatBytes(entry.size)}</div>
      <time class="file-time">${escapeHTML(timeLabel)}</time>
      <div class="file-actions">${copyAction}</div>
    </article>`;
}

function handleFileAction(event) {
  const button = event.target.closest("[data-action]");
  if (!button) {
    const row = event.target.closest("[data-open-directory]");
    if (
      !row ||
      event.target.closest(".row-selection") ||
      event.target.closest(".file-actions")
    ) {
      return;
    }
    const path = row.dataset.openDirectory;
    if (state.selectedPaths.size > 0) {
      toggleSelectedPath(path);
    } else {
      loadDirectory(path);
      switchView("files");
    }
    return;
  }
  const action = button.dataset.action;
  if (
    state.selectedPaths.size > 0 &&
    elements.fileList.contains(button) &&
    action !== "copy"
  ) {
    const path = button.dataset.path || decodeEntry(button.dataset.entry)?.path;
    if (path) toggleSelectedPath(path);
    return;
  }
  if (action === "open") {
    loadDirectory(button.dataset.path);
    switchView("files");
    return;
  }
  if (action === "copy") {
    copyText(button.dataset.path, "服务器路径已复制");
    return;
  }
  const entry = decodeEntry(button.dataset.entry);
  if (!entry) return;
  if (action === "preview") openPreview(entry);
  if (action === "download") startDownload(entry);
}

function handleSelectionChange(event) {
  const checkbox = event.target.closest("[data-select-path]");
  if (!checkbox) return;
  if (checkbox.checked) {
    state.selectedPaths.add(checkbox.dataset.selectPath);
  } else {
    state.selectedPaths.delete(checkbox.dataset.selectPath);
  }
  renderFiles();
}

function toggleSelectedPath(path) {
  if (state.selectedPaths.has(path)) {
    state.selectedPaths.delete(path);
  } else {
    state.selectedPaths.add(path);
  }
  renderFiles();
}

function visibleFileEntries() {
  const query = elements.searchInput.value.trim().toLocaleLowerCase();
  return query
    ? state.entries.filter((entry) => entry.name.toLocaleLowerCase().includes(query))
    : state.entries;
}

function selectedEntries() {
  return state.entries.filter((entry) => state.selectedPaths.has(entry.path));
}

function renderSelectionBar() {
  const selected = selectedEntries();
  const visible = visibleFileEntries();
  const visibleSelectedCount = visible.filter((entry) => state.selectedPaths.has(entry.path)).length;
  const allVisibleSelected = visible.length > 0 && visibleSelectedCount === visible.length;

  elements.selectionBar.hidden = selected.length === 0 || state.view !== "files";
  elements.selectionCount.textContent = `已选 ${selected.length} 项`;
  if (elements.selectionToggleAll) {
    elements.selectionToggleAll.textContent = allVisibleSelected ? "取消全选" : "全选";
  }
  elements.selectionRename.disabled = selected.length !== 1;
  elements.selectionRename.title = selected.length === 1
    ? `重命名 ${selected[0].name}`
    : "每次只能重命名一个项目";
  const canExtract = selected.length === 1 &&
    selected[0].type === "file" &&
    selected[0].name.toLocaleLowerCase().endsWith(".zip");
  elements.selectionExtract.hidden = !canExtract;
  elements.selectionExtract.disabled = !canExtract;
  elements.selectionMove.disabled = selected.length === 0;
  elements.selectAllCheckbox.checked = allVisibleSelected;
  elements.selectAllCheckbox.indeterminate = visibleSelectedCount > 0 && !allVisibleSelected;
  document.body.classList.toggle(
    "selection-active",
    selected.length > 0 && state.view === "files",
  );
}

function toggleVisibleSelection() {
  const visible = visibleFileEntries();
  const allSelected = visible.length > 0 &&
    visible.every((entry) => state.selectedPaths.has(entry.path));
  for (const entry of visible) {
    if (allSelected) {
      state.selectedPaths.delete(entry.path);
    } else {
      state.selectedPaths.add(entry.path);
    }
  }
  renderFiles();
}

function clearSelection() {
  state.selectedPaths.clear();
  renderFiles();
}

function openRenameDialog() {
  const entries = selectedEntries();
  if (entries.length !== 1) return;
  const entry = entries[0];
  elements.renameError.textContent = "";
  elements.renameInput.value = entry.name;
  elements.renameDialog.showModal();
  queueMicrotask(() => {
    elements.renameInput.focus();
    const extensionIndex = entry.type === "file"
      ? entry.name.lastIndexOf(".")
      : -1;
    const selectionEnd = extensionIndex > 0 ? extensionIndex : entry.name.length;
    elements.renameInput.setSelectionRange(0, selectionEnd);
  });
}

async function handleRenameSelection(event) {
  event.preventDefault();
  const entries = selectedEntries();
  if (entries.length !== 1) {
    elements.renameDialog.close();
    return;
  }
  elements.renameError.textContent = "";
  elements.confirmRenameButton.disabled = true;
  try {
    await renameSelection(
      state.currentPath,
      entries[0].path,
      elements.renameInput.value,
    );
    elements.renameDialog.close();
    state.selectedPaths.clear();
    await loadDirectory(state.currentPath);
    showToast("重命名完成", elements.renameInput.value.trim());
  } catch (error) {
    elements.renameError.textContent = error?.message || "重命名失败";
  } finally {
    elements.confirmRenameButton.disabled = false;
  }
}

async function extractSelected() {
  const entries = selectedEntries();
  if (
    entries.length !== 1 ||
    entries[0].type !== "file" ||
    !entries[0].name.toLocaleLowerCase().endsWith(".zip")
  ) {
    return;
  }
  const entry = entries[0];
  elements.selectionExtract.disabled = true;
  try {
    const result = await extractSelection(state.currentPath, entry.path);
    state.selectedPaths.clear();
    await loadDirectory(state.currentPath);
    showToast("解压完成", `${result.name} · ${result.files} 个文件`);
  } catch (error) {
    showToast("解压失败", error?.message || "请求失败");
  } finally {
    elements.selectionExtract.disabled = false;
  }
}

async function openMovePicker() {
  const entries = selectedEntries();
  if (!entries.length) return;
  state.pickerPurpose = "move";
  state.pickerPath = "";
  elements.pickerTitle.textContent = `移动 ${entries.length} 个项目`;
  elements.pickerConfirmButton.textContent = "移动到这里";
  elements.pickerDialog.showModal();
  await renderPicker();
}

async function downloadSelected() {
  const entries = selectedEntries();
  if (!entries.length) return;
  const directory = state.currentPath;
  const paths = entries.map((entry) => entry.path);
  const count = entries.length;
  // Clear selection immediately so checkboxes and the batch bar dismiss cleanly.
  clearSelection();

  if (count === 1 && entries[0].type !== "directory") {
    startDownload(entries[0]);
    return;
  }

  elements.selectionDownload.disabled = true;
  try {
    const archive = await prepareSelectionArchive(directory, paths);
    const segments = String(archive?.url || "").split("/").filter(Boolean);
    const archiveID = segments[segments.length - 1] || "";
    const archiveName = archive?.name || `打包 ${count} 个项目.zip`;
    const estimatedSize = Number(archive?.estimatedSize) || 0;
    enqueueDownloadTask({
      kind: "archive",
      name: archiveName,
      path: "",
      archiveID,
      fallbackURL: archive.url,
      size: estimatedSize,
      isEstimated: true,
      mime: "application/zip",
    });
  } catch (error) {
    showToast("无法准备打包下载", error?.message || "请求失败");
  } finally {
    elements.selectionDownload.disabled = false;
  }
}

function openDeleteDialog() {
  const entries = selectedEntries();
  if (!entries.length) return;
  const folders = entries.filter((entry) => entry.type === "directory").length;
  const files = entries.length - folders;
  const parts = [];
  if (files) parts.push(`${files} 个文件`);
  if (folders) parts.push(`${folders} 个文件夹`);
  elements.deleteSummary.textContent = `即将删除 ${parts.join("和")}。`;
  elements.deleteDialog.showModal();
}

async function confirmDeleteSelection() {
  const entries = selectedEntries();
  if (!entries.length) {
    elements.deleteDialog.close();
    return;
  }
  elements.confirmDeleteButton.disabled = true;
  try {
    await deleteSelection(
      state.currentPath,
      entries.map((entry) => entry.path),
    );
    elements.deleteDialog.close();
    state.selectedPaths.clear();
    await loadDirectory(state.currentPath);
    showToast("删除完成", `已删除 ${entries.length} 个项目`);
  } catch (error) {
    showToast("删除失败", error?.message || "请求失败");
  } finally {
    elements.confirmDeleteButton.disabled = false;
  }
}

function handleBreadcrumbClick(event) {
  const button = event.target.closest("[data-path]");
  if (button) loadDirectory(button.dataset.path);
}

function openFolderDialog() {
  elements.folderError.textContent = "";
  elements.folderNameInput.value = "";
  elements.folderDialog.showModal();
  queueMicrotask(() => elements.folderNameInput.focus());
}

async function handleCreateFolder(event) {
  event.preventDefault();
  elements.folderError.textContent = "";
  try {
    await createFolder(state.currentPath, elements.folderNameInput.value);
    elements.folderDialog.close();
    showToast("文件夹已创建", elements.folderNameInput.value);
    await loadDirectory(state.currentPath);
  } catch (error) {
    elements.folderError.textContent = error?.message || "创建失败";
  }
}

function setUploadTarget(path) {
  state.uploadTarget = normalizePath(path);
  const displayPath = formatDirectoryPath(state.uploadTarget);
  elements.uploadTargetPath.textContent = displayPath;
  elements.uploadTargetPath.title = displayPath;
}

function addSelectedFiles(files) {
  if (!files?.length) return;
  uploadQueue.addFiles(Array.from(files), state.uploadTarget);
  switchView("uploads");
}

function renderUploads() {
  const items = uploadQueue.items;
  elements.uploadsEmpty.hidden = items.length > 0;
  elements.clearCompletedButton.hidden = !items.some((item) => item.status === "complete");
  const currentIDs = Array.from(
    elements.uploadList.children,
    (element) => element.dataset.uploadId,
  );
  const nextIDs = items.map((item) => item.localID);
  const queueChanged = currentIDs.length !== nextIDs.length ||
    currentIDs.some((id, index) => id !== nextIDs[index]);
  if (queueChanged) {
    elements.uploadList.innerHTML = items.map(uploadItemTemplate).join("");
  }
  Array.from(elements.uploadList.children).forEach((element, index) => {
    updateUploadItem(element, items[index]);
  });
}

function uploadItemTemplate(item) {
  const type = fileType({ name: item.file.name, type: "file", mime: item.file.type });

  return `
    <article class="upload-item" data-upload-id="${item.localID}">
      <div class="type-block ${escapeHTML(type.className)}" title="${escapeHTML(type.label)}" aria-hidden="true">${fileIconSVG(type.icon)}</div>
      <div class="upload-item-main">
        <div class="upload-item-title">
          <strong>${escapeHTML(item.file.name)}</strong>
          <span class="upload-percent" data-upload-field="percent">0%</span>
        </div>
        <div class="progress" role="progressbar" aria-label="${escapeHTML(item.file.name)} 上传进度"
          aria-valuenow="0" aria-valuemin="0" aria-valuemax="100">
          <span data-upload-progress></span>
        </div>
        <div class="upload-meta">
          <span data-upload-field="status"></span>
          <span data-upload-field="uploaded"></span>
          <span data-upload-field="remaining"></span>
          <span data-upload-field="route" hidden></span>
          <span data-upload-field="speed" hidden></span>
          <span data-upload-field="eta" hidden></span>
          <span data-upload-field="error" hidden></span>
        </div>
      </div>
      <div class="upload-item-actions"></div>
    </article>`;
}

function updateUploadItem(element, item) {
  if (!element || !item) return;
  const displayedBytes = Math.min(
    item.file.size,
    item.offset + (item.inflightBytes || 0),
  );
  const remainingBytes = Math.max(0, item.file.size - displayedBytes);
  const percent = item.status === "complete" || item.file.size === 0
    ? 100
    : Math.min(
        99.9,
        Math.floor((displayedBytes / item.file.size) * 1000) / 10,
      );
  const percentLabel = Number.isInteger(percent) ? String(percent) : percent.toFixed(1);
  const statusText = uploadStatusText(item);
  const route = item.status === "complete"
    ? ""
    : item.route === "lan"
      ? "局域网直连"
      : item.route === "stun"
        ? "STUN 高速通道"
        : "";
  const timingActive = ["uploading", "retrying"].includes(item.status) &&
    remainingBytes > 0;
  const speed = item.speed > 0
    ? `${formatBytes(item.speed)}/s`
    : timingActive ? "正在计算速度" : "";
  const eta = item.speed > 0 && timingActive
    ? `预计剩余 ${formatRemainingTime(remainingBytes / item.speed)}`
    : timingActive ? "预计剩余时间计算中" : "";

  element.classList.toggle("error", item.status === "error");
  setUploadField(element, "percent", `${percentLabel}%`);
  setUploadField(
    element,
    "uploaded",
    `已上传 ${formatBytes(displayedBytes)} / ${formatBytes(item.file.size)}`,
  );
  setUploadField(element, "remaining", `剩余 ${formatBytes(remainingBytes)}`);
  setUploadField(element, "status", statusText);
  setUploadField(element, "route", route);
  setUploadField(element, "speed", speed);
  setUploadField(element, "eta", eta);
  setUploadField(element, "error", item.error || "");

  const progress = element.querySelector(".progress");
  if (progress?.getAttribute("aria-valuenow") !== String(percent)) {
    progress.setAttribute("aria-valuenow", String(percent));
  }
  const progressFill = element.querySelector("[data-upload-progress]");
  if (progressFill && progressFill.style.width !== `${percent}%`) {
    progressFill.style.width = `${percent}%`;
  }

  const controlsKey = [
    item.status,
    item.result?.serverPath ? "path" : "",
  ].join(":");
  const controls = element.querySelector(".upload-item-actions");
  if (controls && controls.dataset.controlsKey !== controlsKey) {
    controls.innerHTML = uploadControlsTemplate(item);
    controls.dataset.controlsKey = controlsKey;
  }
}

function setUploadField(element, name, value) {
  const field = element.querySelector(`[data-upload-field="${name}"]`);
  if (!field) return;
  if (field.textContent !== value) field.textContent = value;
  if (field.hidden !== !value) field.hidden = !value;
}

function uploadControlsTemplate(item) {
  let controls = "";
  if (["uploading", "retrying", "queued"].includes(item.status)) {
    controls += `<button class="action-button" type="button" data-upload-action="pause" data-id="${item.localID}">暂停</button>`;
  }
  if (["paused", "error"].includes(item.status)) {
    controls += `<button class="action-button" type="button" data-upload-action="resume" data-id="${item.localID}">继续</button>`;
  }
  if (item.status === "complete" && item.result?.serverPath) {
    controls += `<button class="action-button" type="button" data-upload-action="copy" data-id="${item.localID}">复制路径</button>`;
  }
  if (item.status !== "complete") {
    controls += `<button class="action-button danger" type="button" data-upload-action="cancel" data-id="${item.localID}">取消</button>`;
  }
  return controls;
}

function handleUploadAction(event) {
  const button = event.target.closest("[data-upload-action]");
  if (!button) return;
  const id = button.dataset.id;
  switch (button.dataset.uploadAction) {
    case "pause":
      uploadQueue.pause(id);
      break;
    case "resume":
      uploadQueue.resume(id);
      break;
    case "cancel":
      uploadQueue.cancel(id);
      break;
    case "copy": {
      const item = uploadQueue.find(id);
      if (item?.result?.serverPath) {
        copyText(item.result.serverPath, "服务器路径已复制");
      }
      break;
    }
  }
}

function refreshRecent() {
  return loadRecentPage("");
}

async function loadRecentPage(after) {
  const request = ++state.recentRequest;
  if (!after) {
    state.recentNext = "";
    elements.recentList.replaceChildren();
    elements.recentEmpty.hidden = true;
  }
  elements.recentMore.hidden = true;
  elements.recentLoading.textContent = after ? "正在加载更多…" : "正在读取记录…";
  elements.recentLoading.hidden = false;
  try {
    const response = await loadRecent(recentSort, after);
    if (request !== state.recentRequest) return;
    const rows = response.entries.map(entry => fileRowTemplate({ ...entry, type: "file" }, true));
    elements.recentList.insertAdjacentHTML("beforeend", rows.join(""));
    state.recentNext = response.next || "";
    const count = elements.recentList.childElementCount;
    elements.recentEmpty.hidden = count > 0;
    elements.recentLoading.hidden = !count || Boolean(state.recentNext);
    elements.recentLoading.textContent = `已加载全部 ${count} 条记录`;
    delete elements.recentMore.dataset.retry;
    elements.recentMore.textContent = "加载更多";
    elements.recentMore.hidden = !state.recentNext;
  } catch (error) {
    if (request !== state.recentRequest) return;
    if (after && error.status === 409) return refreshRecent();
    elements.recentLoading.hidden = true;
    elements.recentMore.dataset.retry = "true";
    elements.recentMore.textContent = "加载失败，点击重试";
    elements.recentMore.hidden = false;
    showToast("无法读取最近上传", error?.message || "请求失败");
  }
}

function refreshUsersView() {
  if (state.usersTab === "downloads") return refreshOperationAudit();
  return refreshUsers();
}

function switchUsersTab(tab) {
  if (!isAdmin()) return;
  state.usersTab = tab === "downloads" ? "downloads" : "accounts";
  const downloads = state.usersTab === "downloads";
  document.querySelector("#users-accounts-panel").hidden = downloads;
  document.querySelector("#users-downloads-panel").hidden = !downloads;
  elements.newUserButton.hidden = downloads;
  document.querySelectorAll("[data-users-tab]").forEach((button) => {
    const active = button.dataset.usersTab === state.usersTab;
    button.classList.toggle("active", active);
    button.setAttribute("aria-selected", String(active));
  });
  void refreshUsersView();
}

function operationLogRow(record) {
  const { action = "download", kind, status, destination } = record;
  const paths = record.paths || [];
  const actions = {
    download: kind === "zip" ? "打包下载" : "下载",
    upload: "上传", rename: "重命名", move: "移动", delete: "删除",
    mkdir: "新建文件夹", extract: "解压",
  };
  const results = {
    complete: action === "download" ? "传输完成" : "成功",
    partial: action === "download" ? "分段传输" : "部分完成",
    interrupted: "已中断", failed: "失败",
  };
  const archive = action === "download" && kind === "zip";
  const multiple = paths.length > 1;
  const title = archive ? record.name : multiple ? `${paths.length} 个项目` : paths[0] || record.name || "—";
  const target = action === "move" ? (destination ? destination + "/" : "/") : destination;
  const size = action === "download" || (action === "upload" && status === "complete")
    ? `<small>${formatBytes(record.bytes || 0)}</small>` : "";
  let details = "";
  if ((archive || multiple) && paths.length) {
    const done = new Set(record.completed || []);
    const items = paths.map(path => {
      const result = done.size ? (done.has(path) ? "已完成 · " : "未完成 · ") : "";
      return `<li>${result}${escapeHTML(path)}</li>`;
    }).join("");
    details = `<details><summary>查看明细（${paths.length} 项）</summary><ul>${items}</ul></details>`;
  }
  return `<div class="audit-row">
    <div class="audit-filename">
      <strong>${escapeHTML(record.username)}</strong>
      <span>${escapeHTML(title)}</span>
      ${target ? `<span class="audit-target">→ ${escapeHTML(target)}</span>` : ""}
      ${details}
    </div>
    <span class="audit-action" data-action-type="${escapeHTML(action)}">${actions[action] || "文件操作"}${size}</span>
    <span class="audit-network">${record.network === "external" ? "外网" : "局域网"}</span>
    <span class="audit-status" data-status="${escapeHTML(status)}">${results[status] || "未知"}</span>
    <time class="audit-time" datetime="${escapeHTML(record.finishedAt)}">${new Date(record.finishedAt).toLocaleString("zh-CN", { hour12: false })}</time>
  </div>`;
}

async function refreshOperationAudit() {
  if (!isAdmin() || state.usersTab !== "downloads") return;
  const requestID = ++operationAuditRequestID;
  const form = document.querySelector("#download-audit-filters");
  const data = new FormData(form);
  const list = document.querySelector("#download-audit-list");
  const message = document.querySelector("#download-audit-message");
  const prev = document.querySelector("#download-audit-prev");
  const next = document.querySelector("#download-audit-next");
  list.replaceChildren();
  message.hidden = false;
  message.textContent = "正在读取操作日志…";
  prev.disabled = true;
  next.disabled = true;
  const filters = { offset: String(state.auditOffset) };
  const username = data.get("username").trim();
  if (username) filters.username = username;
  const date = data.get("date");
  if (date) {
    const day = new Date(date + "T00:00:00");
    filters.from = day.toISOString();
    day.setDate(day.getDate() + 1);
    filters.until = day.toISOString();
  }
  try {
    const response = await listOperationAudit(filters);
    if (requestID !== operationAuditRequestID || !isAdmin() || state.usersTab !== "downloads") return;
    const records = response.records || [];
    list.innerHTML = records.map(operationLogRow).join("");
    message.hidden = records.length > 0;
    message.textContent = "暂无符合条件的操作日志";
    state.auditNextOffset = response.nextOffset;
    prev.disabled = state.auditOffset === 0;
    next.disabled = !response.hasMore;
    document.querySelector("#download-audit-page").textContent = `第 ${Math.floor(state.auditOffset / 50) + 1} 页`;
  } catch (error) {
    if (requestID !== operationAuditRequestID || !isAdmin()) return;
    message.textContent = error?.message || "无法读取操作日志";
    prev.disabled = state.auditOffset === 0;
  }
}

async function refreshUsers() {
  if (!isAdmin()) return;
  elements.usersLoading.hidden = false;
  elements.usersEmpty.hidden = true;
  try {
    const [response, providersResponse, settingsResponse] = await Promise.all([
      listUsers(),
      listTokenProviders().catch(() => ({ providers: [], aliases: {} })),
      loadAdminSettings().catch(() => null),
    ]);
    state.users = response.users || [];
    state.availableTokenProviders = providersResponse?.providers || [];
    state.tokenProviderAliases = providersResponse?.aliases || {};
    if (settingsResponse && typeof settingsResponse.externalDownloadLimitKBps === "number") {
      renderExternalDownloadLimit(settingsResponse.externalDownloadLimitKBps);
    }
    renderUsers();
  } catch (error) {
    showToast("无法读取用户列表", error?.message || "请求失败");
  } finally {
    elements.usersLoading.hidden = true;
  }
}

function renderExternalDownloadLimit(kbps) {
  if (!elements.externalDownloadLimitInput) return;
  if (kbps <= 0) {
    elements.externalDownloadLimitInput.value = "0";
    return;
  }
  const mbps = kbps / 1024;
  elements.externalDownloadLimitInput.value = Number.isInteger(mbps)
    ? String(mbps)
    : mbps.toFixed(2).replace(/\.?0+$/, "");
}

async function handleSaveRateLimit(event) {
  event.preventDefault();
  if (!isAdmin() || !elements.externalDownloadLimitInput) return;
  const mbps = Number(elements.externalDownloadLimitInput.value);
  if (!Number.isFinite(mbps) || mbps < 0) {
    showToast("输入无效", "请输入大于或等于 0 的限速数值");
    return;
  }
  const kbps = Math.round(mbps * 1024);
  elements.saveRateLimitButton.disabled = true;
  try {
    const saved = await saveAdminSettings({ externalDownloadLimitKBps: kbps });
    const actualKBps = saved?.externalDownloadLimitKBps ?? kbps;
    renderExternalDownloadLimit(actualKBps);
    showToast(
      "限速已生效",
      actualKBps > 0 ? `外网总下载已限制为 ${(actualKBps / 1024).toFixed(2).replace(/\.?0+$/, "")} MB/s` : "已取消外网下载限速",
    );
  } catch (error) {
    showToast("保存失败", error?.message || "请求失败");
  } finally {
    elements.saveRateLimitButton.disabled = false;
  }
}

function renderUsers() {
  const users = state.users || [];
  elements.usersEmpty.hidden = users.length > 0;
  elements.usersList.innerHTML = users.map((user) => {
    const roleLabel = user.role === "admin" ? "管理员" : "普通用户";
    const rootDisplay = user.rootPath ? `/${user.rootPath}` : "/";
    const isSelf = state.user?.username === user.username;
    const statusTags = [];
    if (user.builtIn) statusTags.push('<span class="role-badge subtle">系统内置</span>');
    if (isSelf) statusTags.push('<span class="role-badge accent">当前</span>');
    if (user.role === "admin") {
      statusTags.push('<span class="role-badge subtle">全部 Token 用量</span>');
    } else {
      if (user.canControlOpenClaw) {
        statusTags.push('<span class="role-badge accent">小龙虾控制</span>');
      }
      if (Array.isArray(user.tokenProviders) && user.tokenProviders.length > 0) {
        const providerTitles = user.tokenProviders
          .map((name) => formatProviderLabel(name))
          .join(", ");
        statusTags.push(
          `<span class="role-badge accent" title="${escapeHTML(providerTitles)}">Token 用量 (${user.tokenProviders.length})</span>`,
        );
      }
    }
    if (user.disabled) statusTags.push('<span class="role-badge danger">已禁用</span>');

    const actions = user.builtIn
      ? '<span class="user-builtin-note">环境变量配置</span>'
      : `
        <button class="action-pill" type="button" data-user-action="edit" data-username="${escapeHTML(user.username)}">编辑</button>
        ${isSelf ? "" : `<button class="action-pill danger" type="button" data-user-action="delete" data-username="${escapeHTML(user.username)}">删除</button>`}
      `;

    return `
      <div class="user-row${user.disabled ? " is-disabled" : ""}">
        <div class="user-primary">
          <strong class="user-name">${escapeHTML(user.username)}</strong>
          <div class="user-tags">${statusTags.join("")}</div>
        </div>
        <div class="user-role">
          <span class="role-badge${user.role === "admin" ? " accent" : ""}">${roleLabel}</span>
        </div>
        <div class="user-root" title="${escapeHTML(user.serverRootPath || rootDisplay)}">
          <code>${escapeHTML(rootDisplay)}</code>
          <span class="user-server-root">${escapeHTML(user.serverRootPath || "")}</span>
        </div>
        <div class="user-actions">${actions}</div>
      </div>`;
  }).join("");
}

function handleUserAction(event) {
  const button = event.target.closest("[data-user-action]");
  if (!button) return;
  const username = button.dataset.username;
  const user = state.users.find((item) => item.username === username);
  if (!user) return;
  if (button.dataset.userAction === "edit") {
    openEditUserDialog(user);
  } else if (button.dataset.userAction === "delete") {
    openDeleteUserDialog(user);
  }
}

function renderUserTokenProviderCheckboxes(selectedProviders = []) {
  const selectedSet = new Set(Array.isArray(selectedProviders) ? selectedProviders : []);
  const all = [...new Set([...(state.availableTokenProviders || []), ...selectedSet])];
  if (!all.length) {
    elements.userTokenProvidersList.innerHTML = '<span class="field-hint">未在 openclaw.json 中检测到可用的 Token 账号。</span>';
    return;
  }
  elements.userTokenProvidersList.innerHTML = all.map((name) => {
    const alias = state.tokenProviderAliases?.[name];
    const display = alias && alias !== name ? `${alias} (${name})` : name;
    return `
      <label class="provider-checkbox-item">
        <input type="checkbox" value="${escapeHTML(name)}"${selectedSet.has(name) ? " checked" : ""} />
        <span>${escapeHTML(display)}</span>
      </label>
    `;
  }).join("");
}

function selectedUserTokenProviders() {
  return Array.from(
    elements.userTokenProvidersList.querySelectorAll('input[type="checkbox"]:checked'),
  ).map((input) => input.value);
}

function openCreateUserDialog() {
  state.editingUser = null;
  elements.userDialogTitle.textContent = "新建用户";
  elements.userUsernameInput.value = "";
  elements.userUsernameInput.disabled = false;
  elements.userPasswordLabel.textContent = "密码";
  elements.userPasswordInput.value = "";
  elements.userPasswordInput.required = true;
  elements.userPasswordInput.placeholder = "至少 4 位";
  elements.userRoleSelect.value = "user";
  elements.userRoleSelect.disabled = false;
  elements.userRootInput.value = "";
  elements.userOpenClawCheckbox.checked = false;
  renderUserTokenProviderCheckboxes([]);
  elements.userDisabledCheckbox.checked = false;
  elements.userDisabledCheckbox.disabled = false;
  elements.userFormError.textContent = "";
  syncUserRoleFields();
  elements.userDialog.showModal();
  queueMicrotask(() => elements.userUsernameInput.focus());
}

function openEditUserDialog(user) {
  state.editingUser = user;
  const isSelf = state.user?.username === user.username;
  elements.userDialogTitle.textContent = `编辑用户 · ${user.username}`;
  elements.userUsernameInput.value = user.username;
  elements.userUsernameInput.disabled = true;
  elements.userPasswordLabel.textContent = "重置密码（可选）";
  elements.userPasswordInput.value = "";
  elements.userPasswordInput.required = false;
  elements.userPasswordInput.placeholder = "留空则保持原密码";
  elements.userRoleSelect.value = user.role || "user";
  elements.userRoleSelect.disabled = isSelf;
  elements.userRootInput.value = user.rootPath || "";
  elements.userOpenClawCheckbox.checked = Boolean(user.canControlOpenClaw);
  renderUserTokenProviderCheckboxes(user.tokenProviders || []);
  elements.userDisabledCheckbox.checked = Boolean(user.disabled);
  elements.userDisabledCheckbox.disabled = isSelf;
  elements.userFormError.textContent = "";
  syncUserRoleFields();
  elements.userDialog.showModal();
  queueMicrotask(() => elements.userRootInput.focus());
}

function syncUserRoleFields() {
  const adminRole = elements.userRoleSelect.value === "admin";
  elements.userRootField.hidden = adminRole;
  elements.userOpenClawField.hidden = adminRole;
  elements.userTokenProvidersField.hidden = adminRole;
  if (adminRole) {
    elements.userRootInput.value = "";
    elements.userOpenClawCheckbox.checked = true;
  }
}

async function openUserRootPicker() {
  state.pickerPurpose = "userRoot";
  state.pickerPath = normalizePath(elements.userRootInput.value);
  elements.pickerTitle.textContent = "选择用户根目录";
  elements.pickerConfirmButton.textContent = "选择当前目录";
  elements.pickerDialog.showModal();
  await renderPicker();
}

async function handleSaveUser(event) {
  event.preventDefault();
  elements.userFormError.textContent = "";
  const isEdit = Boolean(state.editingUser);
  const username = elements.userUsernameInput.value.trim();
  const password = elements.userPasswordInput.value;
  const role = elements.userRoleSelect.value;
  const rootPath = role === "admin" ? "" : elements.userRootInput.value.trim();
  const canControlOpenClaw = role === "admin" ? true : elements.userOpenClawCheckbox.checked;
  const tokenProviders = role === "admin" ? [] : selectedUserTokenProviders();
  const disabled = elements.userDisabledCheckbox.checked;

  elements.userSubmitButton.disabled = true;
  try {
    if (isEdit) {
      await updateUser(state.editingUser.username, {
        password,
        role,
        rootPath,
        canControlOpenClaw,
        tokenProviders,
        disabled,
      });
      showToast("用户已更新", state.editingUser.username);
    } else {
      await createUser({
        username,
        password,
        role,
        rootPath,
        canControlOpenClaw,
        tokenProviders,
        disabled,
      });
      showToast("用户已创建", username);
    }
    elements.userDialog.close();
    await refreshUsers();
  } catch (error) {
    elements.userFormError.textContent = error?.message || "保存失败";
  } finally {
    elements.userSubmitButton.disabled = false;
  }
}

function openDeleteUserDialog(user) {
  state.deletingUsername = user.username;
  elements.deleteUserSummary.textContent = `确认删除用户“${user.username}”吗？`;
  elements.deleteUserDialog.showModal();
}

async function confirmDeleteUser() {
  const username = state.deletingUsername;
  if (!username) return;
  elements.confirmDeleteUserButton.disabled = true;
  try {
    await deleteUser(username);
    elements.deleteUserDialog.close();
    state.deletingUsername = "";
    showToast("用户已删除", username);
    await refreshUsers();
  } catch (error) {
    showToast("删除失败", error?.message || "请求失败");
  } finally {
    elements.confirmDeleteUserButton.disabled = false;
  }
}

async function openFolderPicker() {
  state.pickerPurpose = "upload";
  state.pickerPath = state.uploadTarget;
  elements.pickerTitle.textContent = "选择上传目录";
  elements.pickerConfirmButton.textContent = "选择当前目录";
  elements.pickerDialog.showModal();
  await renderPicker();
}

async function renderPicker() {
  elements.pickerList.innerHTML = '<div class="loading-state">正在读取目录</div>';
  try {
    const response = await listFiles(state.pickerPath);
    state.pickerPath = response.path;
    elements.pickerCurrentPath.textContent = formatDirectoryPath(response.path);
    elements.pickerUpButton.disabled = !response.path;
    if (state.pickerPurpose === "move") {
      const invalidDestination = response.path === state.currentPath ||
        selectedEntries().some((entry) =>
          entry.type === "directory" &&
          (response.path === entry.path ||
            response.path.startsWith(`${entry.path}/`))
        );
      elements.pickerConfirmButton.disabled = invalidDestination;
      elements.pickerConfirmButton.title = invalidDestination
        ? "不能移动到当前目录、项目自身或其子目录"
        : "";
    } else {
      elements.pickerConfirmButton.disabled = false;
      elements.pickerConfirmButton.title = "";
    }
    const directories = response.entries.filter((entry) => entry.type === "directory");
    elements.pickerList.innerHTML = directories.length
      ? directories.map((entry) => `
          <button class="picker-entry" type="button" data-picker-path="${escapeHTML(entry.path)}">
            <span class="picker-entry-icon" aria-hidden="true">${fileIconSVG("folder")}</span>
            <span>${escapeHTML(entry.name)}</span>
          </button>`).join("")
      : '<div class="empty-state compact"><span>没有子文件夹</span></div>';
  } catch (error) {
    elements.pickerList.innerHTML = `<div class="empty-state compact"><span>${escapeHTML(error?.message || "读取失败")}</span></div>`;
  }
}

function handlePickerClick(event) {
  const button = event.target.closest("[data-picker-path]");
  if (!button) return;
  state.pickerPath = button.dataset.pickerPath;
  renderPicker();
}

function pickerGoUp() {
  const segments = state.pickerPath.split("/").filter(Boolean);
  segments.pop();
  state.pickerPath = segments.join("/");
  renderPicker();
}

async function confirmPickerPath() {
  if (state.pickerPurpose === "upload") {
    setUploadTarget(state.pickerPath);
    elements.pickerDialog.close();
    return;
  }
  if (state.pickerPurpose === "userRoot") {
    elements.userRootInput.value = state.pickerPath;
    elements.pickerDialog.close();
    return;
  }
  const entries = selectedEntries();
  if (!entries.length) {
    elements.pickerDialog.close();
    return;
  }
  elements.pickerConfirmButton.disabled = true;
  try {
    await moveSelection(
      state.currentPath,
      entries.map((entry) => entry.path),
      state.pickerPath,
    );
    elements.pickerDialog.close();
    state.selectedPaths.clear();
    await loadDirectory(state.currentPath);
    showToast("移动完成", `已移动 ${entries.length} 个项目`);
  } catch (error) {
    showToast("移动失败", error?.message || "请求失败");
    elements.pickerConfirmButton.disabled = false;
  }
}

async function openPreview(entry) {
  state.previewEntry = entry;
  elements.previewTitle.textContent = entry.name;
  elements.previewMeta.textContent = `${formatBytes(entry.size)}，${formatDate(entry.modifiedAt)}`;
  elements.previewContent.replaceChildren();
  elements.previewDialog.showModal();

  if (entry.previewTooLarge) {
    elements.previewContent.append(previewNotice(
      "文件超过在线预览上限",
      "为避免占用过多手机内存，请下载后使用本地应用打开。",
    ));
    return;
  }

  const source = contentURL(entry.path);
  if (entry.preview === "image") {
    const image = document.createElement("img");
    image.alt = entry.name;
    image.src = source;
    elements.previewContent.append(image);
    return;
  }
  if (entry.preview === "video") {
    const video = document.createElement("video");
    video.controls = true;
    video.preload = "metadata";
    video.src = source;
    elements.previewContent.append(video);
    return;
  }
  if (entry.preview === "audio") {
    const audio = document.createElement("audio");
    audio.controls = true;
    audio.preload = "metadata";
    audio.src = source;
    elements.previewContent.append(audio);
    return;
  }
  if (entry.preview === "pdf") {
    const frame = document.createElement("iframe");
    frame.title = entry.name;
    frame.src = source;
    elements.previewContent.append(frame);
    return;
  }
  if (["text", "markdown", "json", "table"].includes(entry.preview)) {
    const loading = previewNotice("正在准备预览", "读取文件内容…");
    elements.previewContent.append(loading);
    try {
      const text = await loadPreviewText(source, entry.size);
      elements.previewContent.replaceChildren();
      if (entry.preview === "markdown") {
        elements.previewContent.append(renderMarkdown(text.value));
      } else if (entry.preview === "json") {
        elements.previewContent.append(renderJSONPreview(text.value));
      } else if (entry.preview === "table") {
        const delimiter = entry.name.toLocaleLowerCase().endsWith(".tsv") ? "\t" : ",";
        elements.previewContent.append(renderTablePreview(
          parseDelimitedText(text.value, delimiter),
          entry.name,
        ));
      } else {
        const pre = document.createElement("pre");
        pre.textContent = text.value;
        elements.previewContent.append(pre);
      }
      if (text.truncated) {
        elements.previewContent.append(previewFootnote("预览仅显示文件前 2 MiB"));
      }
    } catch (error) {
      elements.previewContent.replaceChildren(previewNotice(
        "无法生成预览",
        error?.message || "文件内容读取失败",
      ));
    }
    return;
  }
  if (["document", "spreadsheet", "presentation", "archive"].includes(entry.preview)) {
    elements.previewContent.append(previewNotice("正在准备预览", "正在本地解析文件内容…"));
    try {
      const preview = await loadStructuredPreview(entry.path);
      elements.previewContent.replaceChildren(renderStructuredPreview(preview));
    } catch (error) {
      elements.previewContent.replaceChildren(previewNotice(
        "无法生成预览",
        error?.message || "文件格式可能不完整",
      ));
    }
    return;
  }
  elements.previewContent.append(previewNotice(
    "暂不支持在线预览",
    "可以下载后使用本地应用打开。",
  ));
}

async function loadPreviewText(source, fileSize) {
  const limit = 2 * 1024 * 1024;
  const response = await fetch(source, {
    headers: { Range: `bytes=0-${limit - 1}` },
    credentials: "same-origin",
  });
  if (!response.ok && response.status !== 206) {
    throw new APIError(`读取失败 (${response.status})`, response.status);
  }
  const value = await response.text();
  return {
    value,
    truncated: fileSize > limit,
  };
}

function previewNotice(title, message) {
  const notice = document.createElement("div");
  notice.className = "preview-message";
  const heading = document.createElement("strong");
  heading.textContent = title;
  const copy = document.createElement("span");
  copy.textContent = message;
  notice.append(heading, copy);
  return notice;
}

function previewFootnote(message) {
  const note = document.createElement("div");
  note.className = "preview-footnote";
  note.textContent = message;
  return note;
}

function renderJSONPreview(value) {
  const pre = document.createElement("pre");
  pre.className = "code-preview";
  try {
    pre.textContent = JSON.stringify(JSON.parse(value), null, 2);
  } catch {
    pre.textContent = value;
  }
  return pre;
}

function renderMarkdown(value) {
  const article = document.createElement("article");
  article.className = "markdown-preview";
  const lines = value.replace(/\r\n?/g, "\n").split("\n");
  let code = null;
  let codeLines = [];
  let list = null;
  const finishList = () => {
    list = null;
  };
  for (const line of lines) {
    if (line.trim().startsWith("```")) {
      finishList();
      if (code) {
        code.textContent = codeLines.join("\n");
        code = null;
        codeLines = [];
      } else {
        const pre = document.createElement("pre");
        code = document.createElement("code");
        codeLines = [];
        pre.append(code);
        article.append(pre);
      }
      continue;
    }
    if (code) {
      codeLines.push(line);
      continue;
    }
    const heading = line.match(/^(#{1,6})\s+(.+)$/);
    if (heading) {
      finishList();
      const element = document.createElement(`h${heading[1].length}`);
      element.textContent = heading[2];
      article.append(element);
      continue;
    }
    const listItem = line.match(/^\s*([-*+]|\d+\.)\s+(.+)$/);
    if (listItem) {
      const ordered = /\d+\./.test(listItem[1]);
      if (!list || list.tagName !== (ordered ? "OL" : "UL")) {
        list = document.createElement(ordered ? "ol" : "ul");
        article.append(list);
      }
      const item = document.createElement("li");
      item.textContent = listItem[2];
      list.append(item);
      continue;
    }
    finishList();
    if (line.startsWith(">")) {
      const quote = document.createElement("blockquote");
      quote.textContent = line.replace(/^>\s?/, "");
      article.append(quote);
    } else if (/^([-*_])(?:\s*\1){2,}\s*$/.test(line)) {
      article.append(document.createElement("hr"));
    } else if (line.trim()) {
      const paragraph = document.createElement("p");
      paragraph.textContent = line;
      article.append(paragraph);
    } else {
      article.append(document.createElement("br"));
    }
  }
  if (code) code.textContent = codeLines.join("\n");
  return article;
}

function parseDelimitedText(value, delimiter) {
  const rows = [];
  let row = [];
  let cell = "";
  let quoted = false;
  for (let index = 0; index < value.length && rows.length < 200; index++) {
    const character = value[index];
    if (character === '"') {
      if (quoted && value[index + 1] === '"') {
        cell += '"';
        index++;
      } else {
        quoted = !quoted;
      }
    } else if (character === delimiter && !quoted) {
      row.push(cell);
      cell = "";
    } else if ((character === "\n" || character === "\r") && !quoted) {
      if (character === "\r" && value[index + 1] === "\n") index++;
      row.push(cell);
      rows.push(row.slice(0, 40));
      row = [];
      cell = "";
    } else {
      cell += character;
    }
  }
  if ((cell || row.length) && rows.length < 200) {
    row.push(cell);
    rows.push(row.slice(0, 40));
  }
  return rows;
}

function renderTablePreview(rows, title = "") {
  const section = document.createElement("section");
  section.className = "table-preview";
  if (title) {
    const heading = document.createElement("strong");
    heading.className = "preview-section-title";
    heading.textContent = title;
    section.append(heading);
  }
  const scroller = document.createElement("div");
  scroller.className = "table-scroll";
  const table = document.createElement("table");
  rows.forEach((row, rowIndex) => {
    const tableRow = document.createElement("tr");
    row.forEach((value) => {
      const cell = document.createElement(rowIndex === 0 ? "th" : "td");
      cell.textContent = value;
      tableRow.append(cell);
    });
    table.append(tableRow);
  });
  if (!rows.length) {
    scroller.append(previewNotice("没有可显示的数据", "文件内容为空。"));
  } else {
    scroller.append(table);
  }
  section.append(scroller);
  return section;
}

function renderStructuredPreview(preview) {
  if (preview.kind === "document") {
    const article = document.createElement("article");
    article.className = "document-preview";
    (preview.paragraphs || []).forEach((value) => {
      const paragraph = document.createElement("p");
      paragraph.textContent = value;
      article.append(paragraph);
    });
    if (!article.childElementCount) {
      article.append(previewNotice("没有可显示的正文", "文档可能仅包含图片或复杂对象。"));
    }
    if (preview.truncated) article.append(previewFootnote("文档较长，仅显示部分正文"));
    return article;
  }
  if (preview.kind === "spreadsheet") {
    const workbook = document.createElement("div");
    workbook.className = "workbook-preview";
    (preview.sheets || []).forEach((sheet) => {
      workbook.append(renderTablePreview(sheet.rows || [], sheet.name));
      if (sheet.truncated) workbook.append(previewFootnote(`${sheet.name} 仅显示部分单元格`));
    });
    if (!workbook.childElementCount) {
      workbook.append(previewNotice("没有可显示的表格", "工作簿可能为空。"));
    }
    return workbook;
  }
  if (preview.kind === "presentation") {
    const deck = document.createElement("div");
    deck.className = "slides-preview";
    (preview.slides || []).forEach((slide) => {
      const card = document.createElement("article");
      const number = document.createElement("span");
      number.textContent = String(slide.number).padStart(2, "0");
      card.append(number);
      (slide.paragraphs || []).forEach((value) => {
        const paragraph = document.createElement("p");
        paragraph.textContent = value;
        card.append(paragraph);
      });
      deck.append(card);
    });
    if (!deck.childElementCount) {
      deck.append(previewNotice("没有可显示的文字", "幻灯片可能仅包含图片或图表。"));
    }
    if (preview.truncated) deck.append(previewFootnote("演示文稿较长，仅显示部分幻灯片"));
    return deck;
  }
  if (preview.kind === "archive") {
    const archive = document.createElement("div");
    archive.className = "archive-preview";
    (preview.entries || []).forEach((entry) => {
      const row = document.createElement("div");
      const icon = document.createElement("span");
      icon.className = "archive-entry-icon";
      icon.innerHTML = fileIconSVG(entry.directory ? "folder" : fileType({ name: entry.name, type: "file" }).icon);
      const name = document.createElement("strong");
      name.textContent = entry.name;
      const size = document.createElement("span");
      size.textContent = entry.directory ? "文件夹" : formatBytes(entry.size);
      row.append(icon, name, size);
      archive.append(row);
    });
    if (!archive.childElementCount) {
      archive.append(previewNotice("压缩包为空", "没有可显示的文件。"));
    }
    if (preview.truncated) archive.append(previewFootnote("文件较多，仅显示前 400 项"));
    return archive;
  }
  return previewNotice("暂不支持在线预览", "可以下载后使用本地应用打开。");
}

function clearPreview() {
  state.previewEntry = null;
  elements.previewContent.replaceChildren();
}

function startDownload(entry) {
  if (!entry || entry.type === "directory") return;
  enqueueDownloadTask({
    kind: "file",
    name: entry.name,
    path: entry.path,
    archiveID: "",
    fallbackURL: contentURL(entry.path, true),
    size: Number(entry.size) || 0,
    isEstimated: false,
    mime: entry.mime || "application/octet-stream",
    modifiedAt: entry.modifiedAt || "",
  });
}

function enqueueDownloadTask(spec) {
  const task = {
    id: `dl-${nextDownloadTaskID++}`,
    owner: state.user?.username || "",
    kind: spec.kind,
    name: spec.name,
    path: spec.path || "",
    archiveID: spec.archiveID || "",
    fallbackURL: spec.fallbackURL || "",
    resolvedURL: "",
    route: "",
    size: spec.size || 0,
    isEstimated: Boolean(spec.isEstimated),
    loaded: 0,
    speed: 0,
    mime: spec.mime || "application/octet-stream",
    modifiedAt: spec.modifiedAt || "",
    status: "preparing", // preparing | downloading | ready | saved | external | error | cancelled
    error: "",
    file: null,
    controller: null,
    createdAt: Date.now(),
    lastRenderAt: 0,
  };
  state.downloadTasks.unshift(task);
  openDownloadCenter("active");
  renderDownloadCenter();
  void runDownloadTask(task);
}

async function resolveBestTransferURL(plan) {
  if (!plan) return { url: "", crossOrigin: false, route: "stable" };
  if (plan.lanUrl) {
    try {
      const origin = new URL(plan.lanUrl).origin;
      if (state.transferRoute === "lan" || await probeRoute(origin, 1800)) {
        return { url: plan.lanUrl, crossOrigin: origin !== location.origin, route: "lan" };
      }
    } catch {
      // Ignore malformed LAN URL.
    }
  }
  if (plan.directUrl) {
    try {
      const origin = new URL(plan.directUrl).origin;
      if (state.transferRoute === "stun" || await probeRoute(origin, 3500)) {
        return { url: plan.directUrl, crossOrigin: origin !== location.origin, route: "stun" };
      }
    } catch {
      // Ignore malformed STUN URL.
    }
  }
  return { url: plan.fallbackUrl || "", crossOrigin: false, route: "stable" };
}

async function resolveTaskDownloadPlan(task) {
  try {
    const plan = task.kind === "archive" && task.archiveID
      ? await loadArchiveTransferPlan(task.archiveID)
      : await loadContentTransferPlan(task.path, true);
    const resolved = await resolveBestTransferURL(plan);
    if (resolved.url) return resolved;
  } catch {
    // Fall back to same-origin endpoint.
  }
  return { url: task.fallbackURL, crossOrigin: false, route: "stable" };
}

async function runDownloadTask(task) {
  const controller = new AbortController();
  task.controller = controller;
  try {
    const resolved = await resolveTaskDownloadPlan(task);
    if (task.status === "cancelled") return;
    task.resolvedURL = resolved.url;
    task.route = resolved.route;

    const isIOS = uploadQueue.requiresForeground;
    const tooLargeForIOS = isIOS && task.size > IOS_IN_APP_DOWNLOAD_LIMIT;

    // On Desktop/Android for huge files (>512 MiB), delegate directly to browser download manager
    // so we don't buffer gigabytes in tab memory; on iOS, stream everything <= 256 MiB in-app
    // so the PWA never navigates away or gets stuck on a preview screen!
    if (tooLargeForIOS || (!isIOS && task.size > 512 * 1024 * 1024)) {
      if (!isIOS) {
        triggerHiddenFrameDownload(resolved.url);
        task.status = "saved";
        task.loaded = task.size;
        recordDownloadHistory(task);
        showToast("已交由浏览器下载", task.name);
      } else {
        task.status = "external";
      }
      renderDownloadCenter();
      return;
    }

    task.status = "downloading";
    renderDownloadCenter();

    const response = await fetch(resolved.url, {
      credentials: resolved.crossOrigin ? "omit" : "same-origin",
      cache: "no-store",
      signal: controller.signal,
    });
    if (!response.ok) {
      throw new APIError(`下载失败 (${response.status})`, response.status);
    }

    const contentType = response.headers.get("Content-Type") || task.mime || "application/octet-stream";
    const exactLength = Number(response.headers.get("Content-Length")) || 0;
    const estimatedHeader = Number(response.headers.get("X-ClawFiles-Estimated-Size")) || 0;
    if (exactLength > 0) {
      task.size = exactLength;
      task.isEstimated = false;
    } else if (estimatedHeader > 0 && task.size <= 0) {
      task.size = estimatedHeader;
      task.isEstimated = true;
    }

    const startedAt = performance.now();
    const chunks = [];
    if (response.body?.getReader) {
      const reader = response.body.getReader();
      while (true) {
        const { done, value } = await reader.read();
        if (done) break;
        chunks.push(value);
        task.loaded += value.byteLength;
        const now = performance.now();
        const elapsed = Math.max(0.15, (now - startedAt) / 1000);
        task.speed = task.loaded / elapsed;
        if (now - task.lastRenderAt >= 180) {
          task.lastRenderAt = now;
          renderDownloadCenter();
        }
      }
    } else {
      const blob = await response.blob();
      chunks.push(blob);
      task.loaded = blob.size;
    }

    if (task.status === "cancelled") return;
    task.size = task.loaded || task.size;
    task.isEstimated = false;
    task.speed = 0;

    let file = new File(chunks, task.name, {
      type: contentType,
      lastModified: task.modifiedAt ? (new Date(task.modifiedAt).valueOf() || Date.now()) : Date.now(),
    });
    if (isIOS && typeof navigator.canShare === "function" && !navigator.canShare({ files: [file] })) {
      const genericFile = new File([file], task.name, {
        type: "application/octet-stream",
        lastModified: file.lastModified,
      });
      if (navigator.canShare({ files: [genericFile] })) {
        file = genericFile;
      }
    }
    task.file = file;
    recordDownloadHistory(task);

    if (isIOS) {
      task.status = "ready";
      renderDownloadCenter();
      if (!elements.downloadCenterDialog.open) {
        showToast("下载完成", `${task.name} · 点右上角下载中心保存到“文件”`);
      }
    } else {
      triggerBlobSave(file);
      task.status = "saved";
      renderDownloadCenter();
      showToast("下载完成", task.name);
    }
  } catch (error) {
    if (error?.name === "AbortError" || task.status === "cancelled") {
      return;
    }
    task.status = "error";
    task.speed = 0;
    task.error = error?.message || "下载失败";
    renderDownloadCenter();
  } finally {
    task.controller = null;
  }
}

function triggerBlobSave(file) {
  const blobURL = URL.createObjectURL(file);
  const anchor = document.createElement("a");
  anchor.href = blobURL;
  anchor.download = file.name;
  document.body.append(anchor);
  anchor.click();
  anchor.remove();
  setTimeout(() => URL.revokeObjectURL(blobURL), 60_000);
}

function triggerHiddenFrameDownload(url) {
  if (!url) return;
  let frame = document.getElementById("clawfiles-download-frame");
  if (!frame) {
    frame = document.createElement("iframe");
    frame.id = "clawfiles-download-frame";
    frame.hidden = true;
    frame.style.display = "none";
    frame.setAttribute("aria-hidden", "true");
    document.body.append(frame);
  }
  frame.src = url;
}

async function saveDownloadTaskToDevice(task) {
  if (!task?.file) return;
  try {
    if (uploadQueue.requiresForeground && typeof navigator.share === "function" && navigator.canShare?.({ files: [task.file] })) {
      await navigator.share({
        files: [task.file],
        title: task.file.name,
      });
      task.status = "saved";
      renderDownloadCenter();
      return;
    }
    triggerBlobSave(task.file);
    task.status = "saved";
    renderDownloadCenter();
  } catch (error) {
    if (error?.name !== "AbortError") {
      showToast("无法保存文件", error?.message || "请尝试复制链接到浏览器下载");
    }
  }
}

function openDownloadCenter(tab = "") {
  if (tab === "active" || tab === "history") {
    state.downloadCenterTab = tab;
  }
  renderDownloadCenter();
  if (!elements.downloadCenterDialog.open) {
    elements.downloadCenterDialog.showModal();
  }
}

function handleDownloadCenterTabClick(event) {
  const button = event.target.closest("[data-dl-tab]");
  if (!button) return;
  const tab = button.dataset.dlTab;
  if (tab !== "active" && tab !== "history") return;
  state.downloadCenterTab = tab;
  renderDownloadCenter();
}

function handleDownloadTaskAction(event) {
  const button = event.target.closest("[data-dl-action]");
  if (!button) return;
  const id = button.dataset.dlId;
  const task = state.downloadTasks.find((t) => t.id === id);
  if (!task) return;
  switch (button.dataset.dlAction) {
    case "cancel":
      task.status = "cancelled";
      task.controller?.abort();
      state.downloadTasks = state.downloadTasks.filter((t) => t.id !== id);
      renderDownloadCenter();
      break;
    case "save":
      void saveDownloadTaskToDevice(task);
      break;
    case "copy-link":
      if (task.resolvedURL) {
        const absURL = new URL(task.resolvedURL, location.origin).href;
        void copyText(absURL, "下载链接已复制，可粘贴到 Safari 下载");
      }
      break;
    case "browser":
      if (task.resolvedURL) {
        const anchor = document.createElement("a");
        anchor.href = task.resolvedURL;
        anchor.target = "_blank";
        anchor.rel = "noopener";
        document.body.append(anchor);
        anchor.click();
        anchor.remove();
      }
      break;
    case "retry":
      task.status = "preparing";
      task.loaded = 0;
      task.speed = 0;
      task.error = "";
      task.file = null;
      renderDownloadCenter();
      void runDownloadTask(task);
      break;
    case "remove":
      task.controller?.abort();
      state.downloadTasks = state.downloadTasks.filter((t) => t.id !== id);
      renderDownloadCenter();
      break;
  }
}

function handleDownloadHistoryAction(event) {
  const button = event.target.closest("[data-dl-history-action]");
  if (!button) return;
  const index = Number(button.dataset.index);
  const record = state.downloadHistory[index];
  if (!record) return;
  if (button.dataset.dlHistoryAction === "redownload" && record.path) {
    startDownload({
      name: record.name,
      path: record.path,
      size: record.size || 0,
      type: "file",
    });
  }
}

function clearFinishedDownloads() {
  state.downloadTasks = state.downloadTasks.filter((t) =>
    ["preparing", "downloading"].includes(t.status),
  );
  renderDownloadCenter();
}

function downloadHistoryKey() {
  return state.user?.username ? DOWNLOAD_HISTORY_KEY + ":" + encodeURIComponent(state.user.username) : "";
}

function loadDownloadHistory() {
  try {
    const key = downloadHistoryKey();
    const raw = key ? localStorage.getItem(key) : null;
    const parsed = raw ? JSON.parse(raw) : [];
    state.downloadHistory = Array.isArray(parsed) ? parsed.slice(0, MAX_DOWNLOAD_HISTORY) : [];
  } catch {
    state.downloadHistory = [];
  }
}

function recordDownloadHistory(task) {
  const key = downloadHistoryKey();
  if (!key || task.owner !== state.user?.username) return;
  const record = {
    name: task.name,
    kind: task.kind,
    path: task.path || "",
    size: task.size || task.loaded || 0,
    route: task.route || "",
    downloadedAt: new Date().toISOString(),
  };
  state.downloadHistory = [
    record,
    ...state.downloadHistory.filter((item) => !(item.name === record.name && item.path === record.path && Math.abs(Date.now() - new Date(item.downloadedAt).getTime()) < 3000)),
  ].slice(0, MAX_DOWNLOAD_HISTORY);
  try {
    localStorage.setItem(key, JSON.stringify(state.downloadHistory));
  } catch {
    // Ignore storage quota errors.
  }
}

function clearDownloadHistory() {
  state.downloadHistory = [];
  try {
    const key = downloadHistoryKey();
    if (key) localStorage.removeItem(key);
  } catch {
    // Ignore.
  }
  renderDownloadCenter();
}

function renderDownloadCenter() {
  const tasks = state.downloadTasks || [];
  const history = state.downloadHistory || [];
  const inProgressCount = tasks.filter((t) => ["preparing", "downloading"].includes(t.status)).length;
  const readyCount = tasks.filter((t) => t.status === "ready").length;
  const badgeCount = inProgressCount + readyCount;

  if (elements.downloadCenterBadge) {
    elements.downloadCenterBadge.hidden = badgeCount === 0;
    elements.downloadCenterBadge.textContent = String(badgeCount);
    elements.downloadCenterBadge.dataset.state = inProgressCount > 0 ? "active" : "ready";
  }

  if (elements.dlTabActiveCount) {
    elements.dlTabActiveCount.hidden = tasks.length === 0;
    elements.dlTabActiveCount.textContent = String(tasks.length);
  }
  if (elements.dlTabHistoryCount) {
    elements.dlTabHistoryCount.hidden = history.length === 0;
    elements.dlTabHistoryCount.textContent = String(history.length);
  }

  const showHistory = state.downloadCenterTab === "history";
  elements.downloadCenterTabs?.querySelectorAll("[data-dl-tab]").forEach((btn) => {
    const active = btn.dataset.dlTab === state.downloadCenterTab;
    btn.classList.toggle("active", active);
    btn.setAttribute("aria-selected", String(active));
  });
  if (elements.downloadActivePanel) elements.downloadActivePanel.hidden = showHistory;
  if (elements.downloadHistoryPanel) elements.downloadHistoryPanel.hidden = !showHistory;

  const hasFinished = tasks.some((t) => !["preparing", "downloading"].includes(t.status));
  if (elements.downloadClearFinishedButton) {
    elements.downloadClearFinishedButton.hidden = showHistory || !hasFinished;
  }
  if (elements.downloadClearHistoryButton) {
    elements.downloadClearHistoryButton.hidden = !showHistory || history.length === 0;
  }

  if (elements.downloadActiveEmpty) elements.downloadActiveEmpty.hidden = tasks.length > 0;
  if (elements.downloadActiveList) {
    elements.downloadActiveList.innerHTML = tasks.map(downloadTaskTemplate).join("");
    applyBarWidths(elements.downloadActiveList);
  }

  if (elements.downloadHistoryEmpty) elements.downloadHistoryEmpty.hidden = history.length > 0;
  if (elements.downloadHistoryList) {
    elements.downloadHistoryList.innerHTML = history.map(downloadHistoryTemplate).join("");
  }
}

function routeBadgeLabel(route) {
  if (route === "lan") return "局域网";
  if (route === "stun") return "STUN";
  if (route === "stable") return "中转";
  return "";
}

function downloadTaskTemplate(task) {
  const isRunning = task.status === "preparing" || task.status === "downloading";
  const routeLabel = routeBadgeLabel(task.route);
  const routeHTML = routeLabel ? `<span class="dl-route-badge" data-route="${escapeHTML(task.route)}">${routeLabel}</span>` : "";

  let percent = 0;
  let indeterminate = false;
  if (task.status === "ready" || task.status === "saved") {
    percent = 100;
  } else if (task.status === "preparing") {
    indeterminate = true;
  } else if (task.size > 0) {
    const rawPct = (task.loaded / task.size) * 100;
    percent = task.isEstimated ? Math.min(98, rawPct) : Math.min(100, rawPct);
  } else if (isRunning) {
    indeterminate = true;
  }

  let metaText = "";
  if (task.status === "preparing") {
    metaText = "正在连接高速通道…";
  } else if (task.status === "downloading") {
    const totalPart = task.size > 0
      ? ` / ${task.isEstimated ? "~" : ""}${formatBytes(task.size)}`
      : "";
    const speedPart = task.speed > 1024 ? ` · ${formatBytes(task.speed)}/s` : "";
    metaText = `已下载 ${formatBytes(task.loaded)}${totalPart}${speedPart}`;
  } else if (task.status === "ready") {
    metaText = `已下载 ${formatBytes(task.size || task.loaded)} · 点击右侧按钮保存到手机`;
  } else if (task.status === "saved") {
    metaText = `已完成 · ${formatBytes(task.size || task.loaded)}`;
  } else if (task.status === "external") {
    metaText = `文件较大 (${formatBytes(task.size)})，建议使用系统浏览器下载`;
  } else if (task.status === "error") {
    metaText = task.error || "下载失败";
  }

  let actionsHTML = "";
  if (isRunning) {
    actionsHTML = `<button class="action-pill danger" type="button" data-dl-action="cancel" data-dl-id="${escapeHTML(task.id)}">取消</button>`;
  } else if (task.status === "ready") {
    actionsHTML = `
      <button class="action-pill primary" type="button" data-dl-action="save" data-dl-id="${escapeHTML(task.id)}">存储到“文件”</button>
      <button class="action-pill" type="button" data-dl-action="remove" data-dl-id="${escapeHTML(task.id)}">移除</button>
    `;
  } else if (task.status === "saved") {
    actionsHTML = `
      ${task.file ? `<button class="action-pill" type="button" data-dl-action="save" data-dl-id="${escapeHTML(task.id)}">再次保存</button>` : ""}
      <button class="action-pill" type="button" data-dl-action="remove" data-dl-id="${escapeHTML(task.id)}">移除</button>
    `;
  } else if (task.status === "external") {
    actionsHTML = `
      <button class="action-pill" type="button" data-dl-action="copy-link" data-dl-id="${escapeHTML(task.id)}">复制链接</button>
      <button class="action-pill primary" type="button" data-dl-action="browser" data-dl-id="${escapeHTML(task.id)}">浏览器下载</button>
    `;
  } else if (task.status === "error") {
    actionsHTML = `
      <button class="action-pill primary" type="button" data-dl-action="retry" data-dl-id="${escapeHTML(task.id)}">重试</button>
      ${task.resolvedURL ? `<button class="action-pill" type="button" data-dl-action="copy-link" data-dl-id="${escapeHTML(task.id)}">复制链接</button>` : ""}
      <button class="action-pill" type="button" data-dl-action="remove" data-dl-id="${escapeHTML(task.id)}">移除</button>
    `;
  }

  return `
    <article class="dl-task-card" data-status="${escapeHTML(task.status)}">
      <div class="dl-task-head">
        <span class="dl-task-icon" aria-hidden="true">${fileIconSVG(task.kind === "archive" ? "archive" : "file")}</span>
        <div class="dl-task-info">
          <div class="dl-task-title-row">
            <strong title="${escapeHTML(task.name)}">${escapeHTML(task.name)}</strong>
            ${routeHTML}
          </div>
          <span class="dl-task-meta${task.status === "error" ? " is-error" : ""}">${escapeHTML(metaText)}</span>
        </div>
      </div>
      ${isRunning || task.status === "ready" ? `
        <div class="dl-progress${indeterminate ? " is-indeterminate" : ""}">
          <span data-bar-width="${percent.toFixed(1)}" data-status="${escapeHTML(task.status)}"></span>
        </div>
      ` : ""}
      <div class="dl-task-actions">${actionsHTML}</div>
    </article>
  `;
}

function downloadHistoryTemplate(record, index) {
  const routeLabel = routeBadgeLabel(record.route);
  const routeHTML = routeLabel ? `<span class="dl-route-badge" data-route="${escapeHTML(record.route)}">${routeLabel}</span>` : "";
  const timeText = record.downloadedAt ? formatDate(record.downloadedAt) : "";
  const sizeText = record.size > 0 ? formatBytes(record.size) : "";
  const metaParts = [sizeText, timeText].filter(Boolean).join(" · ");
  const actionHTML = record.path
    ? `<button class="action-pill" type="button" data-dl-history-action="redownload" data-index="${index}">重新下载</button>`
    : `<span class="dl-history-tag">打包归档</span>`;

  return `
    <article class="dl-history-row">
      <span class="dl-task-icon" aria-hidden="true">${fileIconSVG(record.kind === "archive" ? "archive" : "file")}</span>
      <div class="dl-task-info">
        <div class="dl-task-title-row">
          <strong title="${escapeHTML(record.name)}">${escapeHTML(record.name)}</strong>
          ${routeHTML}
        </div>
        <span class="dl-task-meta">${escapeHTML(metaParts)}</span>
      </div>
      <div class="dl-history-actions">${actionHTML}</div>
    </article>
  `;
}

function closeDialog(id) {
  const dialog = document.getElementById(id);
  if (dialog?.open) dialog.close();
}

async function copyText(value, toastMessage = "服务器路径已复制") {
  try {
    await navigator.clipboard.writeText(value);
  } catch {
    const textArea = document.createElement("textarea");
    textArea.value = value;
    textArea.style.position = "fixed";
    textArea.style.opacity = "0";
    document.body.append(textArea);
    textArea.select();
    document.execCommand("copy");
    textArea.remove();
  }
  showToast("路径已复制", toastMessage);
}

function showToast(title, message = "") {
  elements.toastTitle.textContent = title;
  elements.toastMessage.textContent = message;
  elements.toast.classList.add("visible");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => elements.toast.classList.remove("visible"), 2600);
}

function initializeTheme() {
  const storedTheme = localStorage.getItem("clawfiles-theme");
  const theme = storedTheme || (matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light");
  applyTheme(theme);
}

function toggleTheme() {
  applyTheme(elements.root.dataset.theme === "dark" ? "light" : "dark");
}

function applyTheme(theme) {
  elements.root.dataset.theme = theme;
  localStorage.setItem("clawfiles-theme", theme);
  const themeColor = document.querySelector('meta[name="theme-color"]');
  themeColor.content = theme === "dark" ? "#000000" : "#f5f5f7";
}

function uploadStatusText(item) {
  switch (item.status) {
    case "queued":
      return "等待上传";
    case "uploading":
      return "上传中";
    case "retrying":
      return "正在重试";
    case "paused":
      return item.pauseReason === "background"
        ? "已在后台暂停"
        : "已暂停";
    case "complete":
      return "上传完成";
    case "error":
      return "上传失败";
    default:
      return "";
  }
}

function fileType(entry) {
  if (entry.type === "directory") {
    return { label: "文件夹", className: "folder", icon: "folder" };
  }
  const extension = fileExtension(entry.name);
  const mime = String(entry.mime || "").toLowerCase();
  if (["zip", "rar", "7z", "tar", "gz", "bz2", "xz", "zst", "tgz"].includes(extension)) {
    return { label: "压缩包", className: "archive", icon: "archive" };
  }
  if (extension === "apk" || extension === "xapk" || extension === "aab") {
    return { label: "Android 应用", className: "app-package", icon: "app" };
  }
  if (["exe", "msi", "appimage", "deb", "rpm", "pkg", "dmg"].includes(extension)) {
    return { label: "安装程序", className: "executable", icon: "terminal" };
  }
  if (extension === "pdf" || mime === "application/pdf") {
    return { label: "PDF 文档", className: "pdf", icon: "pdf" };
  }
  if (entry.preview === "image" || mime.startsWith("image/")) {
    return { label: "图片", className: "image", icon: "image" };
  }
  if (entry.preview === "video" || mime.startsWith("video/")) {
    return { label: "视频", className: "video", icon: "video" };
  }
  if (entry.preview === "audio" || mime.startsWith("audio/")) {
    return { label: "音频", className: "audio", icon: "audio" };
  }
  if (["doc", "docx", "odt", "rtf", "pages"].includes(extension)) {
    return { label: "文档", className: "document", icon: "document" };
  }
  if (["xls", "xlsx", "ods", "csv", "numbers"].includes(extension)) {
    return { label: "表格", className: "spreadsheet", icon: "spreadsheet" };
  }
  if (["ppt", "pptx", "odp", "key"].includes(extension)) {
    return { label: "演示文稿", className: "presentation", icon: "presentation" };
  }
  if (["go", "js", "jsx", "ts", "tsx", "html", "css", "scss", "vue", "py", "java", "rs", "php", "sh", "ps1", "sql", "xml"].includes(extension)) {
    return { label: "代码", className: "code", icon: "code" };
  }
  if (["txt", "md", "markdown", "log", "json", "yaml", "yml", "toml", "ini", "conf"].includes(extension) || entry.preview === "text") {
    return { label: "文本", className: "text-file", icon: "text" };
  }
  if (extension === "torrent") {
    return { label: "种子文件", className: "torrent", icon: "magnet" };
  }
  if (["iso", "img", "vhd", "vhdx"].includes(extension)) {
    return { label: "磁盘镜像", className: "disk-image", icon: "disc" };
  }
  return { label: extension ? `${extension.toUpperCase()} 文件` : "文件", className: "generic", icon: "file" };
}

function fileExtension(name) {
  const dot = name.lastIndexOf(".");
  if (dot <= 0 || dot === name.length - 1) return "";
  return name.slice(dot + 1).toLowerCase();
}

function fileIconSVG(kind) {
  const paths = {
    folder: '<path class="icon-fill" d="M3.5 7.25h6.1l1.8 2H20.5v8.25a2 2 0 0 1-2 2h-13a2 2 0 0 1-2-2V7.25Z"/><path d="M3.5 7.25V5.7a1.7 1.7 0 0 1 1.7-1.7h4.1l2 2.25h7.2a2 2 0 0 1 2 2v1"/>',
    archive: '<path d="M6 3.5h12v17H6z"/><path d="M10 3.5v3h4v3h-4v3h4v3h-4"/><path d="M10 18.5h4"/>',
    app: '<rect x="4" y="4" width="6" height="6" rx="1.5"/><rect x="14" y="4" width="6" height="6" rx="1.5"/><rect x="4" y="14" width="6" height="6" rx="1.5"/><rect x="14" y="14" width="6" height="6" rx="1.5"/>',
    terminal: '<rect x="3.5" y="4.5" width="17" height="15" rx="2"/><path d="m7 9 2.5 2.5L7 14m5.5 0H17"/>',
    pdf: '<path d="M6 2.75h8l4 4v14.5H6z"/><path d="M14 2.75v4h4"/><path d="M8.5 16.5h7M8.5 13h7"/>',
    image: '<rect x="3.5" y="4" width="17" height="16" rx="2"/><circle cx="9" cy="9" r="1.5"/><path d="m5.5 17 4.25-4.5 3 3 2-2 3.75 3.5"/>',
    video: '<rect x="3.5" y="5" width="17" height="14" rx="2"/><path class="icon-fill" d="m10 9 5 3-5 3V9Z"/>',
    audio: '<path d="M9 17.5V6l9-2v11.5"/><ellipse cx="6.5" cy="17.5" rx="2.5" ry="2"/><ellipse cx="15.5" cy="15.5" rx="2.5" ry="2"/>',
    document: '<path d="M6 2.75h8l4 4v14.5H6z"/><path d="M14 2.75v4h4M9 11h6M9 14.5h6M9 18h4"/>',
    spreadsheet: '<rect x="4" y="3" width="16" height="18" rx="1.5"/><path d="M4 8h16M4 13h16M4 17h16M10 8v13M15 8v13"/>',
    presentation: '<path d="M4 4h16v12H4zM8 20l4-4 4 4"/><path d="M12 8v4l3-2-3-2Z"/>',
    code: '<path d="m9 7-5 5 5 5m6-10 5 5-5 5m-2.5-12-2 14"/>',
    text: '<path d="M6 2.75h8l4 4v14.5H6z"/><path d="M14 2.75v4h4M9 12h6M9 15.5h6M9 19h4"/>',
    magnet: '<path d="M6 4v8a6 6 0 0 0 12 0V4M6 8h4m4 0h4"/><path d="M6 4h4v4H6zm8 0h4v4h-4z"/>',
    disc: '<circle cx="12" cy="12" r="8.5"/><circle cx="12" cy="12" r="2.25"/><path d="M12 3.5V8m0 8v4.5"/>',
    file: '<path d="M6 2.75h8l4 4v14.5H6z"/><path d="M14 2.75v4h4"/>',
  };
  return `<svg class="file-icon" viewBox="0 0 24 24" aria-hidden="true">${paths[kind] || paths.file}</svg>`;
}

function actionIconSVG(kind) {
  const paths = {
    open: '<path d="M3.5 7.5h6l1.7 2H20.5v8.75A1.75 1.75 0 0 1 18.75 20H5.25A1.75 1.75 0 0 1 3.5 18.25V7.5Z"/>',
    preview: '<path d="M2.75 12s3.25-5.5 9.25-5.5 9.25 5.5 9.25 5.5-3.25 5.5-9.25 5.5S2.75 12 2.75 12Z"/><circle cx="12" cy="12" r="2.5"/>',
    copy: '<rect x="8" y="8" width="11" height="11" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/>',
    download: '<path d="M12 3.5v11m0 0 4-4m-4 4-4-4"/><path d="M5 18.5h14"/>',
  };
  return `<svg class="action-icon" viewBox="0 0 24 24" aria-hidden="true">${paths[kind] || ""}</svg>`;
}

function formatBytes(bytes) {
  if (!Number.isFinite(bytes) || bytes < 0) return "";
  if (bytes < 1024) return `${bytes} B`;
  const units = ["KiB", "MiB", "GiB", "TiB"];
  let value = bytes;
  let unit = "";
  for (const candidate of units) {
    value /= 1024;
    unit = candidate;
    if (value < 1024) break;
  }
  const precision = value >= 100 ? 0 : value >= 10 ? 1 : 2;
  return `${value.toFixed(precision)} ${unit}`;
}

function formatRemainingTime(seconds) {
  if (!Number.isFinite(seconds) || seconds <= 0) return "不到 1 秒";
  const roundedSeconds = Math.max(1, Math.ceil(seconds));
  if (roundedSeconds < 60) return `${roundedSeconds} 秒`;
  if (roundedSeconds < 5400) return `${Math.ceil(roundedSeconds / 60)} 分钟`;
  if (roundedSeconds < 172800) {
    const totalMinutes = Math.ceil(roundedSeconds / 60);
    const hours = Math.floor(totalMinutes / 60);
    const minutes = totalMinutes % 60;
    return minutes > 0 ? `${hours} 小时 ${minutes} 分钟` : `${hours} 小时`;
  }
  const totalHours = Math.ceil(roundedSeconds / 3600);
  const days = Math.floor(totalHours / 24);
  const hours = totalHours % 24;
  return hours > 0 ? `${days} 天 ${hours} 小时` : `${days} 天`;
}

function formatDate(value) {
  const date = new Date(value);
  if (Number.isNaN(date.valueOf())) return "";
  const now = new Date();
  const sameDay = date.toDateString() === now.toDateString();
  if (sameDay) {
    return `今天 ${date.toLocaleTimeString("zh-CN", { hour: "2-digit", minute: "2-digit", hour12: false })}`;
  }
  return date.toLocaleString("zh-CN", {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
  });
}

function normalizePath(path) {
  return String(path || "")
    .split("/")
    .filter((segment) => segment && segment !== ".")
    .join("/");
}

function formatDirectoryPath(path) {
  const segments = normalizePath(path).split("/").filter(Boolean);
  return segments.length ? `根目录 / ${segments.join(" / ")}` : "根目录";
}

function encodeEntry(entry) {
  return escapeHTML(encodeURIComponent(JSON.stringify(entry)));
}

function decodeEntry(value) {
  try {
    return JSON.parse(decodeURIComponent(value));
  } catch {
    return null;
  }
}

function escapeHTML(value) {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#039;");
}

function syncOpenClawSubView(shouldLoad = false) {
  const hasContainer = canControlOpenClaw();
  const hasUsage = canViewTokenUsage();
  if (!hasContainer && hasUsage) {
    state.openclawSubTab = "usage";
  } else if (hasContainer && !hasUsage) {
    state.openclawSubTab = "container";
  }
  const showContainer = state.openclawSubTab === "container" && hasContainer;
  const showUsage = state.openclawSubTab === "usage" && hasUsage;

  elements.openclawSubnav.hidden = !(hasContainer && hasUsage);
  elements.openclawSubnav.querySelectorAll("[data-openclaw-tab]").forEach((btn) => {
    const active = btn.dataset.openclawTab === state.openclawSubTab;
    btn.classList.toggle("active", active);
    btn.setAttribute("aria-selected", String(active));
  });
  elements.openclawContainerPanel.hidden = !showContainer;
  elements.openclawUsagePanel.hidden = !showUsage;
  elements.editTokenAliasesButton.hidden = !(showUsage && isAdmin());

  if (showUsage) {
    elements.openclawViewTitle.textContent = hasContainer ? "小龙虾" : "Token 用量";
    elements.openclawViewSubtitle.textContent = "查看今日用量排行，选择账号查看额度与消耗明细。";
    stopOpenClawPolling();
    if (shouldLoad) {
      void refreshTokenUsage(state.selectedTokenProvider, true);
    }
  } else if (showContainer) {
    elements.openclawViewTitle.textContent = hasUsage ? "小龙虾" : "小龙虾状态";
    elements.openclawViewSubtitle.textContent = "实时监控 OpenClaw 容器运行状态，支持启停开关与一键重启。";
    if (shouldLoad) {
      startOpenClawPolling();
    }
  } else {
    stopOpenClawPolling();
  }
}

function handleOpenClawSubTabClick(event) {
  const button = event.target.closest("[data-openclaw-tab]");
  if (!button) return;
  const tab = button.dataset.openclawTab;
  if (tab !== "container" && tab !== "usage") return;
  if (tab === state.openclawSubTab) return;
  state.openclawSubTab = tab;
  syncOpenClawSubView(true);
}

function handleOpenClawRefresh() {
  if (state.openclawSubTab === "usage" && canViewTokenUsage()) {
    return refreshTokenUsage(state.selectedTokenProvider, false);
  } else if (canControlOpenClaw()) {
    return refreshOpenClawStatus(false);
  }
}

function handleTokenProviderClick(event) {
  const button = event.target.closest("[data-token-provider]");
  if (!button) return;
  const provider = button.dataset.tokenProvider;
  if (provider === state.selectedTokenProvider && elements.tokenUsageError.hidden && !elements.refreshOpenClawButton.disabled) return;
  void refreshTokenUsage(provider, false);
}

async function refreshTokenUsage(provider = "", silent = false) {
  if (!canViewTokenUsage()) return;
  const request = ++state.tokenUsageRequest;
  elements.refreshOpenClawButton.disabled = true;
  elements.tokenUsageError.hidden = true;
  elements.tokenUsageUpdatedAt.textContent = "正在查询用量…";
  try {
    const data = await loadTokenUsage(provider);
    if (request !== state.tokenUsageRequest) return;
    state.tokenUsageData = data;
    state.selectedTokenProvider = data.provider || "";
    renderTokenUsage(data);
  } catch (error) {
    if (request !== state.tokenUsageRequest) return;
    const message = error?.message || "无法获取 Token 用量";
    elements.tokenUsageError.textContent = message;
    elements.tokenUsageError.hidden = false;
    elements.tokenUsageUpdatedAt.textContent = "";
    elements.tokenOverview.hidden = true;
    elements.tokenQuotaCard.hidden = elements.tokenMetrics.hidden = elements.tokenDailyPanel.hidden = true;
    if (!silent) {
      showToast("Token 用量查询失败", message);
    }
  } finally {
    if (request === state.tokenUsageRequest) elements.refreshOpenClawButton.disabled = false;
  }
}

function formatProviderLabel(name, labelsMap = null) {
  const fromMap = labelsMap?.[name];
  if (fromMap) return fromMap;
  const fromState = state.tokenProviderAliases?.[name];
  if (fromState) return fromState;
  return name;
}

async function openTokenAliasDialog() {
  if (!isAdmin()) return;
  elements.tokenAliasError.textContent = "";
  elements.tokenAliasList.innerHTML = '<div class="loading-state">正在读取分组…</div>';
  elements.tokenAliasDialog.showModal();
  try {
    const resp = await listTokenProviders();
    const providers = resp?.providers || [];
    const aliases = resp?.aliases || {};
    state.availableTokenProviders = providers;
    state.tokenProviderAliases = aliases;
    if (!providers.length) {
      elements.tokenAliasList.innerHTML = '<div class="empty-state compact"><span>未检测到可用的 sub2api 分组</span></div>';
      return;
    }
    elements.tokenAliasList.innerHTML = providers.map((name) => `
      <label class="field token-alias-row">
        <span><code>${escapeHTML(name)}</code></span>
        <input type="text" maxlength="48" data-alias-provider="${escapeHTML(name)}" value="${escapeHTML(aliases[name] || "")}" placeholder="留空则显示原名称（${escapeHTML(name)}）" />
      </label>
    `).join("");
  } catch (error) {
    elements.tokenAliasList.innerHTML = "";
    elements.tokenAliasError.textContent = error?.message || "读取失败";
  }
}

async function handleSaveTokenAliases(event) {
  event.preventDefault();
  elements.tokenAliasError.textContent = "";
  const aliases = {};
  elements.tokenAliasList.querySelectorAll("[data-alias-provider]").forEach((input) => {
    const key = input.dataset.aliasProvider;
    const val = input.value.trim();
    if (key && val) aliases[key] = val;
  });
  elements.tokenAliasSubmitButton.disabled = true;
  try {
    const resp = await saveTokenProviderAliases(aliases);
    state.tokenProviderAliases = resp?.aliases || {};
    elements.tokenAliasDialog.close();
    showToast("别名已保存", "用户端已同步显示新名称");
    if (state.view === "openclaw" && state.openclawSubTab === "usage") {
      await refreshTokenUsage(state.selectedTokenProvider, true);
    }
  } catch (error) {
    elements.tokenAliasError.textContent = error?.message || "保存失败";
  } finally {
    elements.tokenAliasSubmitButton.disabled = false;
  }
}

function renderTokenOverview(data) {
  if (!data?.todayByProvider) return;
  const rows = [];
  const failed = [];
  const totals = { tokens: 0, cost: 0, requests: 0 };
  for (const name of data.providers) {
    const label = escapeHTML(formatProviderLabel(name, data.providerLabels));
    const today = Object.hasOwn(data.todayByProvider, name) && data.todayByProvider[name];
    if (!today) {
      failed.push(label);
      continue;
    }
    const row = {
      name, label,
      tokens: today.totalTokens,
      cost: today.actualCost || today.cost,
      requests: today.requests,
    };
    rows.push(row);
    for (const key of Object.keys(totals)) totals[key] += row[key];
  }

  const formats = { tokens: formatTokens, cost: formatUSD, requests: formatCount };
  for (const [key, format] of Object.entries(formats)) {
    document.getElementById(`overview-${key}`).textContent = rows.length ? format(totals[key]) : "—";
  }
  document.getElementById("overview-count").textContent = `${rows.length} / ${data.providers.length}`;

  const by = elements.tokenRankBy.value;
  rows.sort((a, b) => b[by] - a[by]);
  const ranking = rows.map((row, index) => {
    const percent = totals.cost ? row.cost / totals.cost * 100 : 0;
    const share = percent > 0 && percent < 0.1 ? "&lt;0.1" : percent.toFixed(1);
    return `
      <button type="button" class="token-rank-row" data-token-provider="${escapeHTML(row.name)}" title="${escapeHTML(row.name)}">
        <span class="rank-position">${index + 1}</span>
        <span class="rank-account">
          <strong class="token-stat-name">${row.label}</strong>
          <span class="rank-usage">${formatTokens(row.tokens)} Token · ${formatCount(row.requests)} 次请求</span>
        </span>
        <span class="rank-share">
          <span class="token-stat-bar"><span data-bar-width="${percent.toFixed(2)}"></span></span>
          <span aria-label="费用占比 ${share}%">${share}%</span>
        </span>
        <strong class="rank-amount">${formatUSD(row.cost)}</strong>
      </button>`;
  }).join("");
  const warning = failed.length
    ? `<div class="openclaw-error" role="status">查询失败，未计入统计：${failed.join("、")}</div>`
    : "";
  elements.tokenRanking.innerHTML = warning + ranking;
  applyBarWidths(elements.tokenRanking);
}

function renderTokenUsage(data) {
  if (!data) return;
  const providers = Array.isArray(data.providers) ? data.providers : [];
  const labelsMap = data.providerLabels || {};
  if (providers.length > 1) {
    elements.tokenProviderTabs.hidden = false;
    elements.tokenProviderTabs.innerHTML = ["", ...providers].map((name) => {
      const label = name ? formatProviderLabel(name, labelsMap) : "全部";
      const titleAttr = name && label !== name ? ` title="${escapeHTML(name)}"` : "";
      return `<button class="provider-pill${name === state.selectedTokenProvider ? " active" : ""}" type="button" data-token-provider="${escapeHTML(name)}"${titleAttr}>${escapeHTML(label)}</button>`;
    }).join("");
  } else {
    elements.tokenProviderTabs.hidden = true;
    elements.tokenProviderTabs.innerHTML = "";
  }

  const checkedTime = data.checkedAt
    ? new Date(data.checkedAt).toLocaleTimeString("zh-CN", { hour12: false })
    : "";
  elements.tokenUsageUpdatedAt.textContent = checkedTime
    ? `数据来源 sub2api · 上次查询 ${checkedTime}`
    : "数据来源 sub2api";

  const overview = Boolean(data.todayByProvider);
  elements.tokenOverview.hidden = !overview;
  elements.tokenQuotaCard.hidden = elements.tokenMetrics.hidden = elements.tokenDailyPanel.hidden = overview;
  if (overview) {
    renderTokenOverview(data);
    return;
  }

  const isActive = Boolean(data.isValid) && (!data.status || String(data.status).toLowerCase() === "active");
  elements.tokenQuotaCard.dataset.state = isActive ? "running" : "error";
  elements.tokenStatusText.textContent = isActive ? "正常 · Active" : (data.status || "异常");
  const currentLabel = data.providerLabel || formatProviderLabel(data.provider || "sub2api", labelsMap);
  elements.tokenProviderName.textContent = currentLabel;
  elements.tokenProviderName.title = data.provider || "";

  const modeLabels = {
    quota_limited: "按额度计费",
    unrestricted: "无限制模式",
    unlimited: "不限额度",
    subscription: "订阅模式",
  };
  const planText = data.planName || modeLabels[data.mode] || "";
  if (planText) {
    elements.tokenPlanBadge.textContent = planText;
    elements.tokenPlanBadge.hidden = false;
  } else {
    elements.tokenPlanBadge.textContent = "";
    elements.tokenPlanBadge.hidden = true;
  }

  const metaParts = [];
  if (data.subscription?.expiresAt) {
    metaParts.push(formatExpirySummary(data.subscription.expiresAt));
  }
  if (data.averageDurationMs > 0) {
    metaParts.push(`平均耗时 ${(data.averageDurationMs / 1000).toFixed(1)}s`);
  }
  if (data.rpm > 0) {
    metaParts.push(`${data.rpm.toFixed(1)} RPM`);
  }
  elements.tokenQuotaMeta.textContent = metaParts.join(" · ") || "sub2api 实时用量";

  const quota = data.quota;
  const sub = data.subscription;
  const today = data.today || {};
  const total = data.total || {};
  const daily = Array.isArray(data.dailyUsage) ? data.dailyUsage : [];
  const unit = quota?.unit || data.unit || "USD";
  if (sub) {
    elements.tokenQuotaProgress.hidden = true;
    elements.tokenQuotaBalanceLabel.textContent = `当前周期剩余 (${unit})`;
    const remainingVal = typeof data.remaining === "number"
      ? data.remaining
      : (sub.weeklyLimitUsd > 0 ? Math.max(0, sub.weeklyLimitUsd - sub.weeklyUsageUsd) : 0);
    elements.tokenQuotaRemaining.textContent = formatUSD(remainingVal);
    if (sub.expiresAt) {
      elements.tokenQuotaDetail.textContent = formatExpiryDaysOnly(sub.expiresAt);
    } else {
      elements.tokenQuotaDetail.textContent = "";
    }
    const windows = [];
    if (sub.dailyLimitUsd > 0) {
      windows.push({
        label: "每日",
        used: sub.dailyUsageUsd || 0,
        limit: sub.dailyLimitUsd,
        resetAt: sub.dailyResetAt || "",
      });
    }
    if (sub.weeklyLimitUsd > 0) {
      windows.push({
        label: "每周",
        used: sub.weeklyUsageUsd || 0,
        limit: sub.weeklyLimitUsd,
        resetAt: sub.weeklyResetAt || "",
      });
    }
    if (sub.monthlyLimitUsd > 0) {
      windows.push({
        label: "每月",
        used: sub.monthlyUsageUsd || 0,
        limit: sub.monthlyLimitUsd,
        resetAt: sub.monthlyResetAt || "",
      });
    }
    if (windows.length) {
      elements.tokenSubWindows.hidden = false;
      const clockSVG = '<svg class="token-reset-icon" viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 7.5V12l3 2"/></svg>';
      elements.tokenSubWindows.innerHTML = windows.map((w) => {
        const pct = Math.max(0, Math.min(100, (w.used / w.limit) * 100));
        const level = pct >= 90 ? "high" : pct >= 70 ? "warn" : "sub-ok";
        const resetText = w.resetAt ? formatResetCountdown(w.resetAt) : "";
        return `
          <div class="token-sub-row">
            <span class="token-sub-label">${escapeHTML(w.label)}</span>
            <div class="token-sub-main">
              <div class="token-sub-bar-line">
                <div class="token-quota-progress token-sub-bar">
                  <span data-bar-width="${pct.toFixed(1)}" data-level="${level}"></span>
                </div>
                <strong class="token-sub-amount">${formatUSD(w.used)} <span>/ ${formatUSD(w.limit)}</span></strong>
              </div>
              ${resetText ? `<div class="token-sub-reset">${clockSVG}<span>${escapeHTML(resetText)}</span></div>` : ""}
            </div>
          </div>
        `;
      }).join("");
      applyBarWidths(elements.tokenSubWindows);
    } else {
      elements.tokenSubWindows.hidden = true;
      elements.tokenSubWindows.innerHTML = "";
    }

    elements.tokenMetric1Label.textContent = "今日费用";
    elements.tokenTodayCost.textContent = formatUSD(today.actualCost || today.cost);
    elements.tokenTodayRequests.textContent = `${formatCount(today.requests)} 次请求`;

    elements.tokenMetric2Label.textContent = "今日 Token";
    elements.tokenTodayTokens.textContent = formatTokens(today.totalTokens);
    elements.tokenTodayTokensSub.textContent = `输入 ${formatTokens(today.inputTokens)} · 输出 ${formatTokens(today.outputTokens)}${today.cacheReadTokens > 0 ? ` · 缓存 ${formatTokens(today.cacheReadTokens)}` : ""}`;

    elements.tokenMetric3Label.textContent = "累计费用";
    elements.tokenTotalCost.textContent = formatUSD(total.actualCost || total.cost);
    elements.tokenTotalRequests.textContent = `${formatCount(total.requests)} 次请求`;

    elements.tokenMetric4Label.textContent = "累计 Token";
    elements.tokenTotalTokens.textContent = formatTokens(total.totalTokens);
    elements.tokenTotalTokensSub.textContent = `输入 ${formatTokens(total.inputTokens)} · 输出 ${formatTokens(total.outputTokens)}${total.cacheReadTokens > 0 ? ` · 缓存 ${formatTokens(total.cacheReadTokens)}` : ""}`;
  } else {
    // Non-subscription accounts: highlight today's spend in the hero card,
    // and highlight this week / last 7 days / cumulative spend below.
    elements.tokenSubWindows.hidden = true;
    elements.tokenSubWindows.innerHTML = "";
    elements.tokenQuotaProgress.hidden = true;
    elements.tokenQuotaBalanceLabel.textContent = `今日费用 (${unit})`;
    elements.tokenQuotaRemaining.textContent = formatUSD(today.actualCost || today.cost);
    elements.tokenQuotaDetail.textContent = `${formatCount(today.requests)} 次请求 · ${formatTokens(today.totalTokens)} tokens`;

    const thisWeek = summarizeWeekUsage(daily);
    const last7Days = summarizeDailyUsage(daily);

    elements.tokenMetric1Label.textContent = "本周已用";
    elements.tokenTodayCost.textContent = formatUSD(thisWeek.cost);
    elements.tokenTodayRequests.textContent = `${formatCount(thisWeek.requests)} 次请求 · ${formatTokens(thisWeek.tokens)} tokens`;

    elements.tokenMetric2Label.textContent = "近 7 天已用";
    elements.tokenTodayTokens.textContent = formatUSD(last7Days.cost);
    elements.tokenTodayTokensSub.textContent = `${formatCount(last7Days.requests)} 次请求 · ${formatTokens(last7Days.tokens)} tokens`;

    elements.tokenMetric3Label.textContent = "今日 Token";
    elements.tokenTotalCost.textContent = formatTokens(today.totalTokens);
    elements.tokenTotalRequests.textContent = `输入 ${formatTokens(today.inputTokens)} · 输出 ${formatTokens(today.outputTokens)}${today.cacheReadTokens > 0 ? ` · 缓存 ${formatTokens(today.cacheReadTokens)}` : ""}`;

    elements.tokenMetric4Label.textContent = "累计已用";
    elements.tokenTotalTokens.textContent = formatUSD(total.actualCost || total.cost);
    elements.tokenTotalTokensSub.textContent = `${formatCount(total.requests)} 次请求 · ${formatTokens(total.totalTokens)} tokens`;
  }

  elements.tokenDailyCount.textContent = daily.length ? `最近 ${daily.length} 天` : "";
  if (!daily.length) {
    elements.tokenDailyList.innerHTML = '<div class="empty-state compact"><span>暂无每日用量记录</span></div>';
  } else {
    const maxDailyValue = Math.max(
      ...daily.map((d) => (d.actualCost > 0 ? d.actualCost : d.totalTokens)),
      1,
    );
    elements.tokenDailyList.innerHTML = daily.map((d) => {
      const value = d.actualCost > 0 ? d.actualCost : d.totalTokens;
      const width = Math.max(3, Math.min(100, (value / maxDailyValue) * 100));
      return `
        <div class="token-stat-row">
          <div class="token-stat-top">
            <strong class="token-stat-name">${escapeHTML(d.date)}</strong>
            <span class="token-stat-cost">${formatUSD(d.actualCost)}</span>
          </div>
          <div class="token-stat-bar"><span data-bar-width="${width.toFixed(1)}"></span></div>
          <div class="token-stat-meta">
            <span>${formatTokens(d.totalTokens)} tokens</span>
            <span>${formatCount(d.requests)} 次请求</span>
          </div>
        </div>
      `;
    }).join("");
    applyBarWidths(elements.tokenDailyList);
  }
}

function summarizeDailyUsage(daily) {
  return (daily || []).reduce(
    (acc, item) => ({
      cost: acc.cost + (Number(item.actualCost) || 0),
      tokens: acc.tokens + (Number(item.totalTokens) || 0),
      requests: acc.requests + (Number(item.requests) || 0),
    }),
    { cost: 0, tokens: 0, requests: 0 },
  );
}

function summarizeWeekUsage(daily) {
  const now = new Date();
  const dayOfWeek = (now.getDay() + 6) % 7; // Monday = 0
  const monday = new Date(now.getFullYear(), now.getMonth(), now.getDate() - dayOfWeek);
  const pad = (n) => String(n).padStart(2, "0");
  const mondayKey = `${monday.getFullYear()}-${pad(monday.getMonth() + 1)}-${pad(monday.getDate())}`;
  const filtered = (daily || []).filter((item) => String(item.date || "") >= mondayKey);
  return summarizeDailyUsage(filtered);
}

function applyBarWidths(container) {
  container.querySelectorAll("[data-bar-width]").forEach((bar) => {
    bar.style.width = `${bar.dataset.barWidth}%`;
  });
}

function formatResetCountdown(isoTime) {
  const target = new Date(isoTime).getTime();
  if (!Number.isFinite(target)) return "";
  const diffMs = target - Date.now();
  if (diffMs <= 0) return "即将重置";
  const totalMinutes = Math.floor(diffMs / 60_000);
  const days = Math.floor(totalMinutes / (24 * 60));
  const hours = Math.floor((totalMinutes % (24 * 60)) / 60);
  const minutes = totalMinutes % 60;
  if (days > 0) return `${days} 天 ${hours} 小时后重置`;
  if (hours > 0) return `${hours} 小时 ${minutes} 分钟后重置`;
  return `${Math.max(1, minutes)} 分钟后重置`;
}

function formatExpirySummary(isoTime) {
  const target = new Date(isoTime);
  if (Number.isNaN(target.getTime())) return "";
  const pad = (n) => String(n).padStart(2, "0");
  return `到期 ${target.getFullYear()}/${pad(target.getMonth() + 1)}/${pad(target.getDate())} ${pad(target.getHours())}:${pad(target.getMinutes())}`;
}

function formatExpiryDaysOnly(isoTime) {
  const target = new Date(isoTime);
  if (Number.isNaN(target.getTime())) return "";
  const diffDays = Math.ceil((target.getTime() - Date.now()) / 86_400_000);
  if (diffDays <= 0) return "已到期";
  return `剩余 ${diffDays} 天`;
}

function formatTokens(value) {
  const n = Number(value) || 0;
  if (n >= 1e9) return `${(n / 1e9).toFixed(2)}B`;
  if (n >= 1e6) return `${(n / 1e6).toFixed(2)}M`;
  if (n >= 1e3) return `${(n / 1e3).toFixed(1)}K`;
  return String(Math.round(n));
}

function formatUSD(value) {
  const n = Number(value) || 0;
  if (n === 0) return "$0.00";
  if (Math.abs(n) < 0.01) return `$${n.toFixed(4)}`;
  return `$${n.toFixed(2)}`;
}

function formatCount(value) {
  const n = Number(value) || 0;
  return n.toLocaleString("zh-CN");
}

function startOpenClawPolling() {
  stopOpenClawPolling();
  if (!canControlOpenClaw() || state.openclawSubTab !== "container") return;
  void refreshOpenClawStatus(true);
  openclawPollTimer = window.setInterval(() => {
    if (
      document.visibilityState === "visible" &&
      state.view === "openclaw" &&
      state.openclawSubTab === "container" &&
      !state.openclawBusy
    ) {
      void refreshOpenClawStatus(true);
    }
  }, 5000);
}

function stopOpenClawPolling() {
  if (openclawPollTimer) {
    clearInterval(openclawPollTimer);
    openclawPollTimer = 0;
  }
}

async function refreshOpenClawStatus(silent = false) {
  if (!canControlOpenClaw()) return;
  try {
    const status = await loadOpenClawStatus();
    state.openclawStatus = status;
    renderOpenClawStatus(status);
  } catch (error) {
    if (!silent) {
      showToast("无法获取小龙虾状态", error?.message || "请求失败");
    }
  }
}

function renderOpenClawStatus(status) {
  if (!status) return;
  const running = Boolean(status.running);
  const exists = Boolean(status.exists);
  const health = String(status.health || "").toLowerCase();
  const rawState = String(status.status || "").toLowerCase();

  let visualState = "stopped";
  let statusLabel = "已停止";
  if (status.error) {
    visualState = "error";
    statusLabel = "连接异常";
  } else if (!exists) {
    visualState = "error";
    statusLabel = "未找到容器";
  } else if (rawState === "restarting") {
    visualState = "starting";
    statusLabel = "正在重启";
  } else if (running) {
    if (health === "starting") {
      visualState = "starting";
      statusLabel = "启动中";
    } else if (health === "unhealthy") {
      visualState = "error";
      statusLabel = "运行异常";
    } else if (health === "healthy") {
      visualState = "running";
      statusLabel = "运行中 · 健康";
    } else {
      visualState = "running";
      statusLabel = "运行中";
    }
  }

  elements.openclawCard.dataset.state = visualState;
  elements.openclawStatusText.textContent = statusLabel;
  elements.openclawContainerName.textContent = status.container || "OpenClaw";
  elements.openclawImageName.textContent = status.image || (exists ? "Docker 容器" : "请检查 OPENCLAW_CONTAINER 配置");

  elements.openclawPowerSwitch.checked = running;
  elements.openclawPowerSwitch.disabled = state.openclawBusy || !exists || Boolean(status.error);
  elements.openclawRestartButton.disabled = state.openclawBusy || !exists || Boolean(status.error);
  elements.openclawSwitchLabel.textContent = running ? "运行中" : "已停止";

  if (status.error) {
    elements.openclawError.textContent = status.error;
    elements.openclawError.hidden = false;
  } else {
    elements.openclawError.textContent = "";
    elements.openclawError.hidden = true;
  }

  const healthMap = {
    healthy: "健康 (healthy)",
    starting: "启动检查中",
    unhealthy: "不健康",
  };
  elements.openclawHealthValue.textContent = running
    ? (healthMap[health] || "正常")
    : "未运行";
  elements.openclawUptimeValue.textContent = running && status.startedAt
    ? formatUptime(status.startedAt)
    : "--";
  const isHostMetrics = status.metricsSource === "host";
  if (elements.openclawCpuLabel) {
    elements.openclawCpuLabel.textContent = isHostMetrics ? "Mac 整机 CPU" : "容器 CPU";
  }
  if (elements.openclawMemoryLabel) {
    elements.openclawMemoryLabel.textContent = isHostMetrics ? "Mac 整机内存" : "容器内存";
  }
  const hasMetrics = isHostMetrics || running;
  elements.openclawCpuValue.textContent = hasMetrics && typeof status.cpuPercent === "number"
    ? `${status.cpuPercent.toFixed(1)}%`
    : "--";
  elements.openclawMemoryValue.textContent = hasMetrics && status.memoryUsageBytes > 0
    ? (status.memoryLimitBytes > 0
        ? `${formatBytes(status.memoryUsageBytes)} / ${formatBytes(status.memoryLimitBytes)}${status.memoryPercent > 0 ? ` (${status.memoryPercent.toFixed(0)}%)` : ""}`
        : formatBytes(status.memoryUsageBytes))
    : "--";

  const checkedTime = status.checkedAt
    ? new Date(status.checkedAt).toLocaleTimeString("zh-CN", { hour12: false })
    : "";
  elements.openclawUpdatedAt.textContent = checkedTime
    ? `每 5 秒自动刷新 · 上次更新 ${checkedTime}`
    : "每 5 秒自动刷新";
}

function handleOpenClawSwitch() {
  if (state.openclawBusy) return;
  const targetRunning = elements.openclawPowerSwitch.checked;
  // Revert toggle visually until the user explicitly confirms.
  elements.openclawPowerSwitch.checked = !targetRunning;
  openOpenClawConfirmDialog(targetRunning ? "start" : "stop");
}

function handleOpenClawRestart() {
  if (state.openclawBusy) return;
  openOpenClawConfirmDialog("restart");
}

function openOpenClawConfirmDialog(action) {
  const containerName = state.openclawStatus?.container || "OpenClaw";
  state.pendingOpenClawAction = action;
  const config = {
    start: {
      title: "启动小龙虾容器",
      subtitle: "即将启动后台容器服务",
      summary: `确认要启动容器“${containerName}”吗？`,
      warning: "启动后容器会自动拉起 OpenClaw 服务。",
      buttonText: "确认启动",
      danger: false,
    },
    stop: {
      title: "停止小龙虾容器",
      subtitle: "高风险操作，请防止误触",
      summary: `确认要停止容器“${containerName}”吗？`,
      warning: "停止后小龙虾服务将暂时离线，直到手动重新开启。",
      buttonText: "确认停止",
      danger: true,
    },
    restart: {
      title: "重启小龙虾容器",
      subtitle: "重启期间服务将短暂中断",
      summary: `确认要重启容器“${containerName}”吗？`,
      warning: "正在进行的会话或任务可能会短暂断开，约数秒后自动恢复。",
      buttonText: "确认重启",
      danger: false,
    },
  }[action];
  if (!config) return;
  elements.openclawConfirmTitle.textContent = config.title;
  elements.openclawConfirmSubtitle.textContent = config.subtitle;
  elements.openclawConfirmSummary.textContent = config.summary;
  elements.openclawConfirmWarning.textContent = config.warning;
  elements.openclawConfirmButton.textContent = config.buttonText;
  elements.openclawConfirmButton.classList.toggle("danger", config.danger);
  elements.openclawConfirmButton.classList.toggle("primary", !config.danger);
  elements.openclawConfirmDialog.showModal();
}

async function confirmOpenClawAction() {
  const action = state.pendingOpenClawAction;
  state.pendingOpenClawAction = "";
  elements.openclawConfirmDialog.close();
  if (!action || state.openclawBusy) return;
  const label = action === "restart"
    ? "正在重启小龙虾"
    : action === "start"
      ? "正在启动小龙虾"
      : "正在停止小龙虾";
  await executeOpenClawAction(action, label);
}

async function executeOpenClawAction(action, progressLabel) {
  state.openclawBusy = true;
  const previousRestartText = elements.openclawRestartButton.textContent;
  elements.openclawPowerSwitch.disabled = true;
  elements.openclawRestartButton.disabled = true;
  if (action === "restart") {
    elements.openclawRestartButton.textContent = "正在重启…";
  }
  elements.openclawStatusText.textContent = progressLabel;
  elements.openclawCard.dataset.state = "starting";
  try {
    const status = await runOpenClawAction(action);
    state.openclawStatus = status;
    renderOpenClawStatus(status);
    const doneTitle = action === "restart"
      ? "小龙虾已重启"
      : action === "start"
        ? "小龙虾已启动"
        : "小龙虾已停止";
    showToast(doneTitle, status.container || "");
  } catch (error) {
    showToast("操作失败", error?.message || "请求失败");
    await refreshOpenClawStatus(true);
  } finally {
    state.openclawBusy = false;
    elements.openclawRestartButton.textContent = previousRestartText;
    if (state.openclawStatus) {
      renderOpenClawStatus(state.openclawStatus);
    }
  }
}

function formatUptime(startedAt) {
  const started = new Date(startedAt).getTime();
  if (!Number.isFinite(started)) return "--";
  const seconds = Math.max(0, Math.floor((Date.now() - started) / 1000));
  const days = Math.floor(seconds / 86400);
  const hours = Math.floor((seconds % 86400) / 3600);
  const minutes = Math.floor((seconds % 3600) / 60);
  if (days > 0) return `${days} 天 ${hours} 小时`;
  if (hours > 0) return `${hours} 小时 ${minutes} 分钟`;
  if (minutes > 0) return `${minutes} 分钟`;
  return `${seconds} 秒`;
}

function registerServiceWorker() {
  void checkForAppUpdate(true);
  window.addEventListener("focus", () => void checkForAppUpdate(false));
  window.addEventListener("pageshow", () => void checkForAppUpdate(false));
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "visible") {
      void checkForAppUpdate(false);
    }
  });
  window.setInterval(() => {
    if (document.visibilityState === "visible") {
      void checkForAppUpdate(false);
    }
  }, 60_000);

  if (!("serviceWorker" in navigator)) return;
  const hadController = Boolean(navigator.serviceWorker.controller);
  navigator.serviceWorker.addEventListener("controllerchange", () => {
    if (!hadController || pwaReloading) return;
    pwaReloading = true;
    location.reload();
  });

  navigator.serviceWorker.register("/sw.js", { updateViaCache: "none" })
    .then((registration) => {
      swRegistration = registration;
      if (registration.waiting && navigator.serviceWorker.controller) {
        waitingServiceWorker = registration.waiting;
        showPWAUpdateBanner();
      }
      registration.addEventListener("updatefound", () => {
        const installing = registration.installing;
        if (!installing) return;
        installing.addEventListener("statechange", () => {
          if (installing.state === "installed" && navigator.serviceWorker.controller) {
            waitingServiceWorker = registration.waiting || installing;
            showPWAUpdateBanner();
          }
        });
      });
    })
    .catch(() => {
      // The web app still works when service workers are unavailable.
    });
}

async function checkForAppUpdate(force = false) {
  const now = Date.now();
  if (!force && now - lastVersionCheckAt < 15_000) return;
  lastVersionCheckAt = now;

  if (swRegistration) {
    swRegistration.update().catch(() => {});
    if (swRegistration.waiting && navigator.serviceWorker.controller) {
      waitingServiceWorker = swRegistration.waiting;
      showPWAUpdateBanner();
    }
  }

  try {
    const response = await fetch("/api/health", {
      method: "GET",
      credentials: "same-origin",
      cache: "no-store",
    });
    if (!response.ok) return;
    const payload = await response.json();
    const version = String(payload?.version || "");
    const releaseVersion = String(payload?.appVersion || "");
    if (releaseVersion && !initialReleaseVersion) {
      applyReleaseVersion(releaseVersion);
    }
    if (!version) return;
    if (!initialAppVersion) {
      initialAppVersion = version;
      return;
    }
    if (version !== initialAppVersion) {
      showPWAUpdateBanner(releaseVersion);
    }
  } catch {
    // Ignore transient offline errors.
  }
}

function applyReleaseVersion(version) {
  const clean = String(version || "").trim();
  if (!clean) return;
  initialReleaseVersion = clean;
  const label = clean.startsWith("v") ? clean : `v${clean}`;
  document.querySelectorAll("[data-app-version]").forEach((node) => {
    node.textContent = label;
  });
}

function showPWAUpdateBanner(nextReleaseVersion = "") {
  if (pwaUpdateDismissed || !elements.pwaUpdateBanner) return;
  if (elements.pwaUpdateTitle) {
    const clean = String(nextReleaseVersion || "").trim();
    const label = clean ? (clean.startsWith("v") ? clean : `v${clean}`) : "";
    elements.pwaUpdateTitle.textContent = label ? `发现新版本 ${label}` : "发现新版本";
  }
  elements.pwaUpdateBanner.hidden = false;
}

async function syncUploadWakeLock() {
  if (!("wakeLock" in navigator)) return;
  const active = uploadQueue.hasActiveUploads() && document.visibilityState === "visible";
  if (!active) {
    await releaseUploadWakeLock();
    return;
  }
  if (uploadWakeLock && !uploadWakeLock.released) return;
  try {
    uploadWakeLock = await navigator.wakeLock.request("screen");
    uploadWakeLock.addEventListener("release", () => {
      uploadWakeLock = null;
    });
  } catch {
    // Wake Lock may be unavailable or denied in low-power mode.
  }
}

async function releaseUploadWakeLock() {
  if (!uploadWakeLock) return;
  const sentinel = uploadWakeLock;
  uploadWakeLock = null;
  try {
    await sentinel.release();
  } catch {
    // Ignore release errors.
  }
}

async function applyPWAUpdate() {
  if (pwaReloading) return;
  elements.pwaUpdateApply.disabled = true;
  elements.pwaUpdateApply.textContent = "正在更新…";
  try {
    if (swRegistration) {
      await swRegistration.update().catch(() => {});
      if (swRegistration.waiting) {
        waitingServiceWorker = swRegistration.waiting;
      }
    }
    if (waitingServiceWorker) {
      waitingServiceWorker.postMessage({ type: "SKIP_WAITING" });
      window.setTimeout(() => {
        if (!pwaReloading) {
          pwaReloading = true;
          location.reload();
        }
      }, 1500);
      return;
    }
    if ("caches" in window) {
      const keys = await caches.keys();
      await Promise.all(
        keys
          .filter((key) => key.startsWith("clawfiles-shell-"))
          .map((key) => caches.delete(key)),
      );
    }
  } catch {
    // Fall through to reload.
  }
  pwaReloading = true;
  location.reload();
}
