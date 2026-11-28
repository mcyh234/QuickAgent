#include "brush_renderer.h"
#include "ipc_client.h"
#include "native_window.h"
#include "rich_renderer.h"
#include "theme_engine.h"
#include "touch_input.h"

#include "imgui.h"
#include "backends/imgui_impl_opengl3.h"
#include <nlohmann/json.hpp>

#include <algorithm>
#include <array>
#include <atomic>
#include <chrono>
#include <cmath>
#include <csignal>
#include <cstdio>
#include <cstring>
#include <mutex>
#include <string>
#include <thread>
#include <unistd.h>
#include <vector>

namespace {

enum class UIMode {
    Panel,
    Ball,
    Crop,
    Hidden
};

struct ProviderItem {
    std::string name;
    std::string model;
    std::string base_url;
};

struct HitBox {
    float x = 0, y = 0, w = 0, h = 0;
    bool Contains(float px, float py, float pad = 0.0f) const {
        return w > 1.0f && h > 1.0f &&
               px >= x - pad && px <= x + w + pad &&
               py >= y - pad && py <= y + h + pad;
    }
};

constexpr const char* kCropActions[3] = {"solve", "translate", "upload_only"};
constexpr const char* kCropLabels[3]  = {"解题", "翻译", "传电脑"};
constexpr const char* kCropHints[3]   = {
    "拖动框选题目 · 点顶部取消",
    "拖动框选文本 · 点顶部取消",
    "拖动框选区域 · 传至电脑端"
};

constexpr int kLangCount = 8;
constexpr const char* kTargetLangs[kLangCount] = {
    "自动", "英语", "日语", "韩语", "法语", "德语", "西班牙语", "俄语"
};
constexpr const char* kTargetLangDisplay[kLangCount] = {
    "自动(英→中 / 中→英)", "英语", "日语", "韩语", "法语", "德语", "西班牙语", "俄语"
};

struct AccentPreset {
    const char* name;
    float r, g, b;
};

constexpr AccentPreset kAccentPresets[] = {
    {"海蓝", 0.23f, 0.51f, 0.98f},
    {"翡翠", 0.06f, 0.72f, 0.51f},
    {"紫罗兰", 0.54f, 0.36f, 0.96f},
    {"珊瑚红", 0.95f, 0.28f, 0.38f},
    {"琥珀金", 0.96f, 0.62f, 0.05f},
    {"青碧", 0.03f, 0.71f, 0.83f},
    {"樱粉", 0.92f, 0.29f, 0.60f},
};

struct AppState {
    std::mutex mu;
    UIMode mode = UIMode::Panel;
    ThemePrefs prefs;

    // Sub-windows
    bool show_settings = false;
    bool show_result = false;
    bool combo_open = false;

    // Pairing & Hosting state
    bool pc_online = false;
    std::string server_name;
    bool hosting_active = false;
    bool hosting_waiting = false;

    // Active crop & solve/translate state
    int crop_mode_idx = 0; // 0=solve, 1=translate, 2=upload_only
    std::string crop_hint = kCropHints[0];
    bool busy_task = false;
    bool is_thinking = false;
    bool thinking_expanded = false;
    bool thinking_auto_collapsed = false;
    std::string result_action = "solve";
    std::string result_reasoning;
    std::string result_answer;

    // Toast
    std::string toast_msg;
    double toast_until = 0.0;
    float toast_anim = 0.0f;

    // Providers
    std::vector<ProviderItem> providers;
    int active_provider = 0;

    // Layout & Hit-test rectangles
    HitBox panel_box{40, 140, 820, 460};
    HitBox settings_box{};
    HitBox result_box{};
    HitBox crop_btn_box{};
    HitBox resize_grip_box{};

    // Resizable result window geometry
    float res_x = 40.0f, res_y = 660.0f;
    float res_w = 880.0f, res_h = 740.0f;
    bool res_pos_init = false;
    bool resizing_result = false;
    float resize_start_x = 0.0f, resize_start_y = 0.0f;
    float resize_orig_w = 0.0f, resize_orig_h = 0.0f;

    // Floating Ball geometry & drag
    float ball_x = 980, ball_y = 600, ball_target_x = 980, ball_r = 68;
    bool ball_dragging = false;
    float ball_drag_start_x = 0, ball_drag_start_y = 0;
    float ball_orig_x = 0, ball_orig_y = 0;
    bool ball_moved = false;

    // Radial Crop Wheel ("滚轮轮盘") state
    bool wheel_holding = false;
    bool wheel_open = false;
    double wheel_down_time = 0.0;
    float wheel_cx = 0.0f, wheel_cy = 0.0f;
    float wheel_finger_x = 0.0f, wheel_finger_y = 0.0f;
    int wheel_hover_idx = 0;
    float wheel_anim = 0.0f;
    float wheel_sector_anim[3] = {0.0f, 0.0f, 0.0f};

    // Language scroll wheel animation
    float lang_wheel_anim = 0.0f;

    // Smooth UI animations
    float panel_anim = 0.0f;
    float settings_anim = 0.0f;
    float result_anim = 0.0f;
    float thinking_anim = 0.0f;

    // Crop drag state
    bool crop_dragging = false;
    float crop_x0 = 0, crop_y0 = 0, crop_x1 = 0, crop_y1 = 0;
    bool hide_one_frame_for_crop = false;
    double hide_crop_until = 0.0;
    std::atomic<int> active_crop_fd{-1};
    std::atomic<uint64_t> crop_gen{0};
};

std::atomic<bool> g_running{true};

void HandleSignal(int) {
    g_running.store(false);
}

void HandleFatalSignal(int sig) {
    char msg[64];
    int len = snprintf(msg, sizeof(msg), "[quickagent] FATAL signal %d\n", sig);
    if (len > 0) {
        (void)write(STDERR_FILENO, msg, (size_t)len);
    }
    _exit(128 + sig);
}

double NowSec() {
    using namespace std::chrono;
    return duration<double>(steady_clock::now().time_since_epoch()).count();
}

inline ImU32 ToCol32(const ImVec4& c, float a_mul = 1.0f) {
    return IM_COL32(
        (int)(std::clamp(c.x, 0.0f, 1.0f) * 255.0f),
        (int)(std::clamp(c.y, 0.0f, 1.0f) * 255.0f),
        (int)(std::clamp(c.z, 0.0f, 1.0f) * 255.0f),
        (int)(std::clamp(c.w * a_mul, 0.0f, 1.0f) * 255.0f)
    );
}

void SetToast(AppState& st, const std::string& msg, double sec = 3.0) {
    std::lock_guard<std::mutex> lk(st.mu);
    st.toast_msg = msg;
    st.toast_until = NowSec() + sec;
}

inline UIMode MinimizedModeLocked(const AppState& st) {
    return st.prefs.floating_ball_mode ? UIMode::Ball : UIMode::Hidden;
}

void LoadAndroidCJKFont(float font_px) {
    ImGuiIO& io = ImGui::GetIO();
    io.Fonts->Clear();

    GLint maxTex = 4096;
    glGetIntegerv(GL_MAX_TEXTURE_SIZE, &maxTex);
    if (maxTex < 2048) maxTex = 2048;

    float safe_px = std::clamp(font_px, 20.0f, 29.0f);

    ImFontGlyphRangesBuilder builder;
    builder.AddRanges(io.Fonts->GetGlyphRangesDefault());
    builder.AddRanges(io.Fonts->GetGlyphRangesChineseSimplifiedCommon());
    builder.AddText(
        // Math, Greek, Matrices, Arrows, UI icons
        "αβγδεζηθικλμνξπρστυφχψωΓΔΘΛΞΠΣΦΨΩ"
        "∑∏∫∂∇√±∓×÷·≤≥≠≈≡∝∼∞∈∉⊂⊃⊆⊇∪∩∅∀∃∠△⊥∥°∴∵⋯…"
        "→←↔⇒⇐⇔↦ℝℤℕℚℂ"
        "⁰¹²³⁴⁵⁶⁷⁸⁹⁺⁻⁼⁽⁾ⁿⁱ₀₁₂₃₄₅₆₇₈₉₊₋₌₍₎"
        "●○•—–「」『』【】（）《》·：+-▌◢◀▶▼▲"
        // All Chinese UI words across Main, Settings, Wheel, Solve & Translate
        "清空屏幕画笔迹框选题目区域拖动取消悬浮球隐藏退出局域网托管模式"
        "缩小吸附边缘等待同意配对电脑端模型供应商配置支持双向同步重新搜索"
        "正在上传截图分析翻译解题失败超时连接本地协同守护未发现接口已完成"
        "橡皮擦撤销恢复清晰模糊音量上下键顶部点击助手状态在线离线急停"
        "停止当前流式长按同时组合按压已中拦截后台推理查看结果收起完全呼出"
        "切换为显示不再进度二选一控制设置浅暗色主题风格液态玻璃安卓配色"
        "滚轮盘转动快捷过程答案展开长宽高图片加载英日韩法德西班牙俄多国"
        "语言重译模拟输入返回关闭自定义海蓝翡翠紫罗兰珊瑚红琥珀金青碧樱粉"
        "外观松手自动原文本身直接转成选定暂未"
    );
    ImVector<ImWchar> ranges;
    builder.BuildRanges(&ranges);

    const char* candidates[] = {
        "/sdcard/QuickAgent/font.ttf",
        "/system/fonts/NotoSansSC-Regular.otf",
        "/system/fonts/MiSans-Regular.ttf",
        "/system/fonts/MiSansVF.ttf",
        "/system/fonts/HarmonyOS_Sans_SC_Regular.ttf",
        "/system/fonts/OPPOSans-Regular.ttf",
        "/system/fonts/NotoSansCJK-Regular.ttc",
        "/system/fonts/DroidSansFallback.ttf",
        "/system/fonts/Roboto-Regular.ttf",
    };

    ImFontConfig cfg;
    cfg.OversampleH = 1;
    cfg.OversampleV = 1;
    cfg.PixelSnapH = true;

    for (const char* path : candidates) {
        if (access(path, R_OK) == 0) {
            io.Fonts->Clear();
            io.Fonts->TexDesiredWidth = std::min((int)maxTex, 2048);
            ImFont* f = io.Fonts->AddFontFromFileTTF(path, safe_px, &cfg, ranges.Data);
            if (f && io.Fonts->Build() && io.Fonts->TexWidth <= maxTex && io.Fonts->TexHeight <= maxTex) {
                fprintf(stderr, "[imgui] loaded font: %s (%.1fpx, atlas %dx%d, maxTex=%d)\n",
                        path, safe_px, io.Fonts->TexWidth, io.Fonts->TexHeight, maxTex);
                return;
            }
            fprintf(stderr, "[imgui] font %s skipped (atlas %dx%d vs maxTex=%d)\n",
                    path, io.Fonts->TexWidth, io.Fonts->TexHeight, maxTex);
        }
    }
    fprintf(stderr, "[imgui] fallback to default ImGui font\n");
    io.Fonts->Clear();
    io.Fonts->AddFontDefault();
    io.Fonts->Build();
}

// ---------- Async IPC Actions ----------

void RefreshStatusAsync(AppState* st) {
    std::thread([st]() {
        nlohmann::json res;
        std::string err;
        if (!AgentIPC::HttpJson("GET", "/local/status", "", res, err, 4)) return;
        std::lock_guard<std::mutex> lk(st->mu);
        st->pc_online = res.value("pc_online", false);
        st->server_name = res.value("server_name", "");
        st->hosting_active = res.value("hosting_active", st->hosting_active);
        st->active_provider = res.value("active_provider", 0);
        if (res.contains("providers") && res["providers"].is_array()) {
            st->providers.clear();
            for (const auto& p : res["providers"]) {
                ProviderItem item;
                item.name = p.value("name", "接口");
                item.model = p.value("model", "-");
                item.base_url = p.value("base_url", "");
                st->providers.push_back(std::move(item));
            }
        }
    }).detach();
}

void RequestHostingAsync(AppState* st, int sw, int sh) {
    {
        std::lock_guard<std::mutex> lk(st->mu);
        if (st->hosting_waiting || st->hosting_active) return;
        st->hosting_waiting = true;
    }
    SetToast(*st, "已向电脑端发送配对与托管请求，请在电脑端点击「同意托管」...", 5.5);

    std::thread([st, sw, sh]() {
        nlohmann::json body = {{"screen_width", sw}, {"screen_height", sh}};
        nlohmann::json res;
        std::string err;
        bool ok = AgentIPC::HttpJson("POST", "/local/hosting/request", body.dump(), res, err, 45);
        std::lock_guard<std::mutex> lk(st->mu);
        st->hosting_waiting = false;
        if (ok && res.value("approved", false)) {
            st->hosting_active = true;
            st->pc_online = true;
            std::string sn = res.value("server_name", "");
            if (!sn.empty()) st->server_name = sn;
            st->mode = MinimizedModeLocked(*st);
            st->toast_msg = st->prefs.floating_ball_mode
                ? "电脑端已同意托管，悬浮窗已缩小吸附屏幕边缘"
                : "电脑端已同意托管，已完全隐藏（按音量+呼出）";
            st->toast_until = NowSec() + 3.5;
        } else {
            st->hosting_active = false;
            std::string msg = ok ? res.value("message", "托管请求未通过或超时") : err;
            st->toast_msg = msg;
            st->toast_until = NowSec() + 3.8;
        }
    }).detach();
}

void StopHostingAsync(AppState* st, BrushFBORenderer* brush) {
    brush->Clear();
    {
        std::lock_guard<std::mutex> lk(st->mu);
        st->hosting_active = false;
        st->hosting_waiting = false;
    }
    SetToast(*st, "已退出局域网托管模式");
    std::thread([]() {
        nlohmann::json res;
        std::string err;
        AgentIPC::HttpJson("POST", "/local/hosting/stop", "{}", res, err, 4);
    }).detach();
}

void TriggerPairAsync(AppState* st) {
    SetToast(*st, "正在局域网内自动搜索并配对电脑端...");
    std::thread([st]() {
        nlohmann::json res;
        std::string err;
        if (AgentIPC::HttpJson("POST", "/local/pair", "{}", res, err, 7) && res.value("paired", false)) {
            {
                std::lock_guard<std::mutex> lk(st->mu);
                st->pc_online = true;
                st->server_name = res.value("server_name", "QuickAgent PC");
            }
            SetToast(*st, "已配对电脑端：" + res.value("server_name", ""));
            RefreshStatusAsync(st);
        } else {
            SetToast(*st, "配对失败：" + (err.empty() ? res.value("error", "未发现电脑端") : err));
        }
    }).detach();
}

void SyncProvidersAsync(AppState* st) {
    SetToast(*st, "正在与电脑端双向同步模型配置...");
    std::thread([st]() {
        nlohmann::json res;
        std::string err;
        if (AgentIPC::HttpJson("POST", "/local/sync-providers", "{}", res, err, 10) && res.value("ok", false)) {
            int cnt = res.value("count", 0);
            SetToast(*st, "双向同步完成，已同步 " + std::to_string(cnt) + " 个供应商配置");
            RefreshStatusAsync(st);
        } else {
            SetToast(*st, "双向同步失败：" + (err.empty() ? res.value("error", "请先配对电脑端") : err));
        }
    }).detach();
}

void CancelCropAnalyzeAsync(AppState* st, const std::string& reason = "已急停取消本次任务") {
    st->crop_gen.fetch_add(1);
    AgentIPC::AbortFd(st->active_crop_fd);
    {
        std::lock_guard<std::mutex> lk(st->mu);
        st->busy_task = false;
        st->is_thinking = false;
        st->crop_dragging = false;
        st->hide_one_frame_for_crop = false;
        st->hide_crop_until = 0.0;
        if (!reason.empty()) {
            st->toast_msg = reason;
            st->toast_until = NowSec() + 2.6;
            if (st->result_answer.empty()) {
                st->result_answer = reason;
            }
        }
    }
    std::thread([]() {
        nlohmann::json out;
        std::string err;
        AgentIPC::HttpJson("POST", "/local/crop-cancel", "{}", out, err, 3);
    }).detach();
}

void RunCropAnalyzeAsync(AppState* st, float nx, float ny, float nw, float nh, std::string action, std::string target_lang) {
    uint64_t gen = st->crop_gen.fetch_add(1) + 1;
    AgentIPC::AbortFd(st->active_crop_fd);
    {
        std::lock_guard<std::mutex> lk(st->mu);
        st->busy_task = true;
        st->is_thinking = false;
        st->thinking_expanded = false;
        st->thinking_auto_collapsed = false;
        st->result_action = action;
        st->result_reasoning.clear();
        st->result_answer = (action == "translate")
            ? "正在后台识别并翻译...（已释放屏幕触控）"
            : "正在后台上传选区并推理...（已释放屏幕触控）";
        st->show_result = true;
    }
    std::thread([st, gen, nx, ny, nw, nh, action, target_lang]() {
        // Wait 65ms so ImGui renders a clean transparent frame before screencap captures!
        usleep(65000);
        if (st->crop_gen.load() != gen) return;
        nlohmann::json body = {
            {"x", nx}, {"y", ny}, {"w", nw}, {"h", nh},
            {"action", action},
            {"target_lang", target_lang}
        };
        nlohmann::json res;
        std::string err;
        bool ok = AgentIPC::HttpJson("POST", "/local/crop-analyze", body.dump(), res, err, 120, &st->active_crop_fd);
        if (st->crop_gen.load() != gen) return;
        std::lock_guard<std::mutex> lk(st->mu);
        st->busy_task = false;
        st->is_thinking = false;
        st->hide_one_frame_for_crop = false;
        st->hide_crop_until = 0.0;
        if (ok) {
            std::string ans = res.value("answer", "");
            std::string reas = res.value("reasoning", "");
            if (ans.empty()) ans = res.value("error", "已完成");
            if (!reas.empty()) {
                st->result_reasoning = reas;
                // Auto-collapse thinking process once final result is ready!
                st->thinking_expanded = false;
                st->thinking_auto_collapsed = true;
            }
            st->result_answer = ans;
            st->show_result = true;
            if (st->mode != UIMode::Panel) {
                std::string label = (action == "translate") ? "翻译完成" : ((action == "upload_only") ? "已上传电脑端" : "后台解题完成");
                st->toast_msg = st->prefs.floating_ball_mode
                    ? (label + "，点击悬浮球查看结果")
                    : (label + "，按音量+键呼出查看结果");
                st->toast_until = NowSec() + 3.5;
            }
        } else {
            st->result_answer = "分析失败或超时：" + err;
            if (st->mode != UIMode::Panel) {
                st->toast_msg = st->prefs.floating_ball_mode
                    ? "后台任务失败，点击悬浮球查看"
                    : "后台任务失败，按音量+键查看";
                st->toast_until = NowSec() + 3.2;
            }
        }
    }).detach();
}

void RunRetranslateAsync(AppState* st, std::string target_lang) {
    uint64_t gen = st->crop_gen.fetch_add(1) + 1;
    AgentIPC::AbortFd(st->active_crop_fd);
    {
        std::lock_guard<std::mutex> lk(st->mu);
        st->busy_task = true;
        st->is_thinking = false;
        st->result_action = "translate";
        st->result_reasoning.clear();
        st->result_answer = "正在重新翻译为「" + target_lang + "」...";
        st->show_result = true;
    }
    std::thread([st, gen, target_lang]() {
        nlohmann::json body = {{"target_lang", target_lang}};
        nlohmann::json res;
        std::string err;
        bool ok = AgentIPC::HttpJson("POST", "/local/retranslate", body.dump(), res, err, 90, &st->active_crop_fd);
        if (st->crop_gen.load() != gen) return;
        std::lock_guard<std::mutex> lk(st->mu);
        st->busy_task = false;
        if (ok) {
            std::string ans = res.value("answer", "");
            if (ans.empty()) ans = res.value("error", "已完成");
            st->result_answer = ans;
        } else {
            st->result_answer = "重译失败：" + err;
        }
    }).detach();
}

void TriggerSimulateInputAsync(AppState* st, std::string text) {
    if (text.empty()) return;
    {
        std::lock_guard<std::mutex> lk(st->mu);
        // Minimize overlay immediately so underlying Android input box gets focus!
        st->mode = MinimizedModeLocked(*st);
        st->toast_msg = "正在向当前输入框模拟输入译文...";
        st->toast_until = NowSec() + 2.2;
    }
    std::thread([st, text]() {
        nlohmann::json res;
        std::string err;
        bool ok = AgentIPC::HttpJson("POST", "/local/simulate-input", nlohmann::json{{"text", text}}.dump(), res, err, 10);
        if (ok && res.value("ok", false)) {
            SetToast(*st, "已模拟输入译文", 2.5);
        } else {
            std::string msg = ok ? res.value("error", "模拟输入失败") : err;
            SetToast(*st, "模拟输入提示：" + msg, 3.6);
        }
    }).detach();
}

// ---------- Radial Wheel Drawing ("滚轮轮盘") ----------

void DrawRadialCropWheel(ImDrawList* dl,
                         ImVec2 center,
                         float anim,
                         int hoverIdx,
                         const float sectorAnim[3],
                         ImVec2 fingerPos,
                         const ThemePalette& pal,
                         float ui_scale) {
    if (anim <= 0.01f) return;
    // Elastic ease-out overshoot for Apple/HyperOS spring feel
    float ease = 1.0f - std::pow(1.0f - std::clamp(anim, 0.0f, 1.0f), 3.0f);
    float rInner = 34.0f * ui_scale * ease;
    float rOuterBase = 104.0f * ui_scale * ease;

    // Soft backdrop shadow
    dl->AddCircleFilled(ImVec2(center.x, center.y + 4.0f * ui_scale), rOuterBase + 10.0f * ui_scale,
                        ToCol32(pal.shadow_col, 0.45f * ease), 48);

    const ImVec4 sectorColors[3] = {
        pal.accent,
        ImVec4(0.06f, 0.73f, 0.51f, 1.0f),
        ImVec4(0.58f, 0.38f, 0.96f, 1.0f)
    };
    constexpr float kPi = 3.14159265f;
    // 3 sectors of 120°: Top (-150°..-30°), Bottom-Right (-30°..90°), Bottom-Left (90°..210°)
    const float startDeg[3] = {-150.0f, -30.0f, 90.0f};

    for (int s = 0; s < 3; ++s) {
        float a0 = (startDeg[s] + 3.0f) * kPi / 180.0f;
        float a1 = (startDeg[s] + 117.0f) * kPi / 180.0f;
        float bump = sectorAnim[s] * 11.0f * ui_scale;
        float rOut = rOuterBase + bump;
        float rIn = rInner + 2.0f * ui_scale;

        constexpr int kSteps = 18;
        std::vector<ImVec2> poly;
        poly.reserve((kSteps + 1) * 2);
        for (int k = 0; k <= kSteps; ++k) {
            float a = a0 + (a1 - a0) * ((float)k / kSteps);
            poly.push_back(ImVec2(center.x + std::cos(a) * rOut, center.y + std::sin(a) * rOut));
        }
        for (int k = kSteps; k >= 0; --k) {
            float a = a0 + (a1 - a0) * ((float)k / kSteps);
            poly.push_back(ImVec2(center.x + std::cos(a) * rIn, center.y + std::sin(a) * rIn));
        }

        // Fill ring sector using triangle strip quads (convex-safe!)
        ImVec4 fillV = (s == hoverIdx)
            ? ImVec4(sectorColors[s].x, sectorColors[s].y, sectorColors[s].z, 0.92f)
            : ImVec4(pal.win_bg.x, pal.win_bg.y, pal.win_bg.z, std::min(0.92f, pal.win_bg.w + 0.08f));
        ImU32 fillCol = ToCol32(fillV, ease);
        ImU32 rimCol = (s == hoverIdx)
            ? IM_COL32(255, 255, 255, (int)(220 * ease))
            : ToCol32(pal.border, 0.75f * ease);

        for (int k = 0; k < kSteps; ++k) {
            ImVec2 o0 = poly[k];
            ImVec2 o1 = poly[k + 1];
            ImVec2 i1 = poly[(kSteps + 1) * 2 - 2 - k];
            ImVec2 i0 = poly[(kSteps + 1) * 2 - 1 - k];
            dl->AddQuadFilled(o0, o1, i1, i0, fillCol);
        }
        // Outer & inner luminous rims
        for (int k = 0; k < kSteps; ++k) {
            dl->AddLine(poly[k], poly[k + 1], rimCol, (s == hoverIdx) ? 2.4f : 1.2f);
        }

        // Label centered in sector
        float midA = (a0 + a1) * 0.5f;
        float rMid = (rIn + rOut) * 0.5f;
        ImVec2 lpos(center.x + std::cos(midA) * rMid, center.y + std::sin(midA) * rMid);
        ImVec2 tsz = ImGui::CalcTextSize(kCropLabels[s]);
        ImU32 tCol = (s == hoverIdx) ? IM_COL32(255, 255, 255, (int)(255 * ease)) : ToCol32(pal.text, ease);
        dl->AddText(ImVec2(lpos.x - tsz.x * 0.5f, lpos.y - tsz.y * 0.5f), tCol, kCropLabels[s]);
    }

    // Center hub + glowing pointer towards finger
    float dx = fingerPos.x - center.x;
    float dy = fingerPos.y - center.y;
    float dist = std::hypot(dx, dy);
    if (dist > 14.0f * ui_scale) {
        float clamped = std::min(dist, rOuterBase * 0.92f);
        ImVec2 tip(center.x + dx / dist * clamped, center.y + dy / dist * clamped);
        dl->AddLine(center, tip, ToCol32(sectorColors[hoverIdx], 0.65f * ease), 3.0f * ui_scale * 0.5f);
        dl->AddCircleFilled(tip, 6.0f * ui_scale * ease, IM_COL32(255, 255, 255, (int)(230 * ease)), 16);
    }

    dl->AddCircleFilled(center, rInner, ToCol32(pal.win_bg, 0.96f * ease), 36);
    dl->AddCircle(center, rInner, ToCol32(sectorColors[hoverIdx], 0.95f * ease), 36, 2.4f);
    ImVec2 csz = ImGui::CalcTextSize(kCropLabels[hoverIdx]);
    dl->AddText(ImVec2(center.x - csz.x * 0.5f, center.y - csz.y * 0.5f), ToCol32(pal.text, ease), kCropLabels[hoverIdx]);
}

} // namespace

int main() {
    setvbuf(stderr, nullptr, _IONBF, 0);
    setvbuf(stdout, nullptr, _IONBF, 0);

    if (getuid() != 0) {
        fprintf(stderr, "Run with su\n");
        return 1;
    }

    signal(SIGINT, HandleSignal);
    signal(SIGTERM, HandleSignal);
    signal(SIGPIPE, SIG_IGN);
    signal(SIGSEGV, HandleFatalSignal);
    signal(SIGABRT, HandleFatalSignal);
    signal(SIGBUS, HandleFatalSignal);
    signal(SIGFPE, HandleFatalSignal);

    fprintf(stderr, "[main] QuickAgent v2.2 native ImGui starting (pid=%d)...\n", (int)getpid());

    NativeOverlayWindow win;
    if (!win.Init("QuickAgentImGui")) {
        fprintf(stderr, "[main] Failed to create SurfaceFlinger EGL overlay\n");
        return 1;
    }

    IMGUI_CHECKVERSION();
    ImGui::CreateContext();
    ImGuiIO& io = ImGui::GetIO();
    io.IniFilename = nullptr;
    io.ConfigFlags |= ImGuiConfigFlags_IsTouchScreen;

    const auto& m0 = win.Metrics();
    float ui_scale = std::clamp((float)std::min(m0.width, m0.height) / 430.0f, 1.35f, 2.7f);
    LoadAndroidCJKFont(14.0f * ui_scale);

    const char* glsl_ver = (win.GLMajorVersion() >= 3) ? "#version 300 es" : "#version 100";
    if (!ImGui_ImplOpenGL3_Init(glsl_ver)) {
        fprintf(stderr, "[main] ImGui_ImplOpenGL3_Init(%s) failed\n", glsl_ver);
        return 1;
    }

    BrushFBORenderer brush;
    if (!brush.Init(m0.width, m0.height, win.GLMajorVersion())) {
        fprintf(stderr, "[main] BrushFBORenderer Init failed\n");
    }

    RichImageCache imgCache;
    ThemeEngine theme;

    AppState st;
    st.prefs = ThemeEngine::LoadPrefs();
    theme.SetTarget(st.prefs);
    theme.UpdateAndApply(1.0f, ui_scale);

    st.ball_r = 28.0f * ui_scale;
    st.ball_x = (float)m0.width - st.ball_r * 0.78f;
    st.ball_target_x = st.ball_x;
    st.ball_y = (float)m0.height * 0.34f;
    st.panel_box.w = std::min((float)m0.width * 0.88f, 360.0f * ui_scale);
    st.panel_box.x = ((float)m0.width - st.panel_box.w) * 0.5f;
    st.panel_box.y = 74.0f * ui_scale;
    st.res_w = (st.prefs.result_win_w >= 260.0f * ui_scale)
        ? std::min(st.prefs.result_win_w, (float)m0.width * 0.94f)
        : std::min((float)m0.width * 0.90f, 376.0f * ui_scale);
    st.res_h = (st.prefs.result_win_h >= 180.0f * ui_scale)
        ? std::min(st.prefs.result_win_h, (float)m0.height * 0.76f)
        : std::min((float)m0.height * 0.44f, 410.0f * ui_scale);
    st.res_x = ((float)m0.width - st.res_w) * 0.5f;
    st.res_y = std::min((float)m0.height - st.res_h - 60.0f * ui_scale, 360.0f * ui_scale);
    st.lang_wheel_anim = (float)st.prefs.target_lang_idx;

    AgentIPC ipc;
    ipc.StartServer(&brush, [&](const std::string& action, const std::string& payload) {
        std::lock_guard<std::mutex> lk(st.mu);
        if (action == "hosting_started") {
            st.hosting_waiting = false;
            st.hosting_active = true;
            st.pc_online = true;
            if (!payload.empty()) st.server_name = payload;
            st.mode = MinimizedModeLocked(st);
            st.toast_msg = st.prefs.floating_ball_mode
                ? "已进入电脑端托管模式，悬浮窗已吸附边缘"
                : "已进入电脑端托管模式，已完全隐藏（按音量+呼出）";
            st.toast_until = NowSec() + 3.2;
        } else if (action == "hosting_stopped") {
            st.hosting_waiting = false;
            st.hosting_active = false;
            brush.Clear();
            st.toast_msg = "已退出局域网托管模式";
            st.toast_until = NowSec() + 2.8;
        } else if (action == "show_panel" || action == "SHOW_PANEL") {
            st.mode = UIMode::Panel;
        } else if (action == "shrink_ball" || action == "SHRINK_BALL") {
            st.mode = MinimizedModeLocked(st);
        } else if (action == "toggle_panel" || action == "TOGGLE_PANEL") {
            st.mode = (st.mode == UIMode::Panel) ? MinimizedModeLocked(st) : UIMode::Panel;
        } else if (action == "hide" || action == "HIDE_ALL") {
            st.mode = UIMode::Hidden;
        } else if (action == "crop_captured") {
            st.hide_one_frame_for_crop = false;
            st.hide_crop_until = 0.0;
            st.crop_dragging = false;
            if (st.mode == UIMode::Crop) st.mode = MinimizedModeLocked(st);
            if (st.busy_task) {
                st.toast_msg = st.prefs.floating_ball_mode
                    ? "已截图并转入后台推理，点击悬浮球查看"
                    : "已截图并转入后台推理，按音量+键查看";
                st.toast_until = NowSec() + 2.6;
            }
        } else if (action == "analyze_stream") {
            st.hide_one_frame_for_crop = false;
            st.hide_crop_until = 0.0;
            if (st.busy_task && !payload.empty()) {
                try {
                    auto j = nlohmann::json::parse(payload);
                    std::string reas = j.value("reasoning", "");
                    std::string ans  = j.value("answer", "");
                    bool thinking    = j.value("thinking", false);
                    st.is_thinking = thinking;
                    if (!reas.empty()) st.result_reasoning = reas;
                    if (!ans.empty()) {
                        st.result_answer = ans;
                        // Thinking finished -> auto-collapse thinking process!
                        if (!st.thinking_auto_collapsed && !st.result_reasoning.empty()) {
                            st.thinking_expanded = false;
                            st.thinking_auto_collapsed = true;
                        }
                    } else if (thinking) {
                        st.thinking_expanded = true;
                    }
                } catch (...) {
                }
            }
        } else if (action == "analyze_delta") {
            st.hide_one_frame_for_crop = false;
            st.hide_crop_until = 0.0;
            if (st.busy_task && !payload.empty()) {
                st.result_answer = payload;
            }
        } else if (action == "clear_brush") {
            brush.Clear();
        } else if (action == "status_update") {
            RefreshStatusAsync(&st);
        } else if (action == "exit" || action == "EXIT") {
            g_running.store(false);
        }
    });

    TouchRouter touch;
    touch.SetDisplayGeometry(m0.phys_width, m0.phys_height, m0.orientation);
    touch.Start(
        // Hit-test callback (called on physical finger-down!)
        [&](float sx, float sy) -> bool {
            std::lock_guard<std::mutex> lk(st.mu);
            if (st.hide_one_frame_for_crop) return false;
            if (st.mode == UIMode::Crop || st.wheel_open || st.resizing_result) return true;
            if (st.mode == UIMode::Panel) {
                float pad = 12.0f * ui_scale;
                if (st.panel_box.Contains(sx, sy, pad)) return true;
                if (st.combo_open && sx >= st.panel_box.x - pad && sx <= st.panel_box.x + st.panel_box.w + pad &&
                    sy >= st.panel_box.y && sy <= st.panel_box.y + st.panel_box.h + 260.0f * ui_scale) {
                    return true;
                }
                if (st.show_settings && st.settings_box.Contains(sx, sy, pad)) return true;
                if (st.show_result && st.result_box.Contains(sx, sy, pad)) return true;
                return false;
            }
            if (st.mode == UIMode::Ball) {
                float hitR = st.ball_r * 1.45f;
                float dx = sx - st.ball_x;
                float dy = sy - st.ball_y;
                return (dx * dx + dy * dy) <= (hitR * hitR);
            }
            return false;
        },
        // Hardware Volume Up / Down key handler (with lock-free instant emergency stop)
        [&](int keycode) {
            if (keycode == TouchRouter::kKeyEmergencyStop) {
                fprintf(stderr, "[main] EMERGENCY STOP triggered by volume keys — releasing touch grab & exiting\n");
                touch.ReleaseGrabNow();
                st.crop_gen.fetch_add(1);
                AgentIPC::AbortFd(st.active_crop_fd);
                g_running.store(false);
                std::thread([]() {
                    usleep(350000);
                    _exit(0);
                }).detach();
                return;
            }
            if (keycode == 114) { // KEY_VOLUMEDOWN
                bool wasBusy = false;
                {
                    std::lock_guard<std::mutex> lk(st.mu);
                    st.hide_one_frame_for_crop = false;
                    st.hide_crop_until = 0.0;
                    st.wheel_holding = false;
                    st.wheel_open = false;
                    st.resizing_result = false;
                    wasBusy = st.busy_task;
                    if (!wasBusy) {
                        if (st.mode == UIMode::Crop) {
                            st.crop_dragging = false;
                            st.mode = st.prefs.floating_ball_mode ? UIMode::Panel : UIMode::Hidden;
                            st.toast_msg = st.prefs.floating_ball_mode ? "已取消框选" : "已取消框选并隐藏（按音量+呼出）";
                            st.toast_until = NowSec() + 2.0;
                        } else if (st.mode == UIMode::Panel) {
                            st.show_settings = false;
                            st.mode = MinimizedModeLocked(st);
                        } else if (st.mode == UIMode::Ball && !st.prefs.floating_ball_mode) {
                            st.mode = UIMode::Hidden;
                        }
                    }
                }
                if (wasBusy) {
                    CancelCropAnalyzeAsync(&st, "已通过音量下键急停取消本次任务");
                }
            } else if (keycode == 115) { // KEY_VOLUMEUP
                std::lock_guard<std::mutex> lk(st.mu);
                st.hide_one_frame_for_crop = false;
                st.hide_crop_until = 0.0;
                st.crop_dragging = false;
                st.wheel_holding = false;
                st.wheel_open = false;
                if (st.prefs.floating_ball_mode) {
                    st.mode = (st.mode == UIMode::Panel) ? UIMode::Ball : UIMode::Panel;
                } else {
                    st.mode = UIMode::Panel;
                }
                RefreshStatusAsync(&st);
            }
        }
    );

    RefreshStatusAsync(&st);
    fprintf(stderr, "[main] QuickAgent v2.2 UI loop started (%dx%d, scale=%.2f)\n", m0.width, m0.height, ui_scale);

    double last_frame = NowSec();
    double last_resize_check = last_frame;
    double last_status_poll = last_frame;
    bool prev_touch_down = false;

    while (g_running.load()) {
        double now = NowSec();
        float dt = (float)std::clamp(now - last_frame, 0.001, 0.08);
        last_frame = now;

        if (now - last_resize_check > 2.0) {
            last_resize_check = now;
            if (win.CheckResize()) {
                const auto& nm = win.Metrics();
                touch.SetDisplayGeometry(nm.phys_width, nm.phys_height, nm.orientation);
                brush.Resize(nm.width, nm.height);
                std::lock_guard<std::mutex> lk(st.mu);
                st.ball_y = std::clamp(st.ball_y, st.ball_r * 2.0f, (float)nm.height - st.ball_r * 2.0f);
                st.ball_target_x = (st.ball_x < nm.width * 0.5f) ? st.ball_r * 0.75f : ((float)nm.width - st.ball_r * 0.75f);
            }
        }
        if (now - last_status_poll > 5.0) {
            last_status_poll = now;
            RefreshStatusAsync(&st);
        }

        // Smoothly update theme colors & apply style
        ThemePrefs curPrefs;
        {
            std::lock_guard<std::mutex> lk(st.mu);
            curPrefs = st.prefs;
        }
        theme.SetTarget(curPrefs);
        theme.UpdateAndApply(dt, ui_scale);
        const ThemePalette& pal = theme.Current();

        const auto& m = win.Metrics();
        TouchStateSnapshot ts = touch.Snapshot();

        // Process touch state machines (Ball, Radial Crop Wheel, Result Resize Grip, Crop Rect)
        UIMode curMode;
        bool hideForCrop = false;
        bool suppressImGuiMouse = false;
        bool triggerCropAnalyze = false;
        bool savePrefsNow = false;
        float cropNormX = 0, cropNormY = 0, cropNormW = 0, cropNormH = 0;
        std::string cropActionToRun, cropTargetLang;

        {
            std::lock_guard<std::mutex> lk(st.mu);
            if (st.hide_one_frame_for_crop && st.hide_crop_until > 0.0 && now > st.hide_crop_until) {
                st.hide_one_frame_for_crop = false;
                st.hide_crop_until = 0.0;
                if (st.mode == UIMode::Crop) st.mode = MinimizedModeLocked(st);
            }
            if (!st.prefs.floating_ball_mode && st.mode == UIMode::Ball) {
                st.mode = UIMode::Hidden;
            }
            curMode = st.mode;
            hideForCrop = st.hide_one_frame_for_crop;

            // Animate panel / settings / result / thinking / wheel springs
            float targetPanel = (curMode == UIMode::Panel && !hideForCrop) ? 1.0f : 0.0f;
            st.panel_anim += (targetPanel - st.panel_anim) * std::min(1.0f, dt * 14.0f);
            float targetSet = (curMode == UIMode::Panel && st.show_settings && !hideForCrop) ? 1.0f : 0.0f;
            st.settings_anim += (targetSet - st.settings_anim) * std::min(1.0f, dt * 14.0f);
            float targetRes = (curMode == UIMode::Panel && st.show_result && !hideForCrop) ? 1.0f : 0.0f;
            st.result_anim += (targetRes - st.result_anim) * std::min(1.0f, dt * 13.0f);
            float targetThink = st.thinking_expanded ? 1.0f : 0.0f;
            st.thinking_anim += (targetThink - st.thinking_anim) * std::min(1.0f, dt * 12.0f);
            float targetWheel = st.wheel_open ? 1.0f : 0.0f;
            st.wheel_anim += (targetWheel - st.wheel_anim) * std::min(1.0f, dt * 16.0f);
            for (int s = 0; s < 3; ++s) {
                float tw = (st.wheel_open && st.wheel_hover_idx == s) ? 1.0f : 0.0f;
                st.wheel_sector_anim[s] += (tw - st.wheel_sector_anim[s]) * std::min(1.0f, dt * 18.0f);
            }
            st.lang_wheel_anim += ((float)st.prefs.target_lang_idx - st.lang_wheel_anim) * std::min(1.0f, dt * 14.0f);
            float targetToast = (!st.toast_msg.empty() && now < st.toast_until) ? 1.0f : 0.0f;
            st.toast_anim += (targetToast - st.toast_anim) * std::min(1.0f, dt * 12.0f);

            // 1. Result Window Bottom-Right Resize Grip
            if (curMode == UIMode::Panel && st.show_result && !hideForCrop) {
                if (ts.down && !prev_touch_down && ts.captured_by_ui && st.resize_grip_box.Contains(ts.x, ts.y, 14.0f * ui_scale)) {
                    st.resizing_result = true;
                    st.resize_start_x = ts.x;
                    st.resize_start_y = ts.y;
                    st.resize_orig_w = st.res_w;
                    st.resize_orig_h = st.res_h;
                } else if (ts.down && st.resizing_result) {
                    st.res_w = std::clamp(st.resize_orig_w + (ts.x - st.resize_start_x),
                                          250.0f * ui_scale, (float)m.width * 0.95f);
                    st.res_h = std::clamp(st.resize_orig_h + (ts.y - st.resize_start_y),
                                          170.0f * ui_scale, (float)m.height * 0.78f);
                } else if (!ts.down && st.resizing_result) {
                    st.resizing_result = false;
                    st.prefs.result_win_w = st.res_w;
                    st.prefs.result_win_h = st.res_h;
                    curPrefs = st.prefs;
                    savePrefsNow = true;
                }
                if (st.resizing_result) suppressImGuiMouse = true;
            }

            // 2. Radial Crop Wheel ("滚轮轮盘") attached to the single [框选] button!
            if (curMode == UIMode::Panel && !hideForCrop && !st.resizing_result) {
                if (ts.down && !prev_touch_down && ts.captured_by_ui &&
                    !st.show_settings && !st.combo_open && st.crop_btn_box.Contains(ts.x, ts.y, 4.0f * ui_scale)) {
                    st.wheel_holding = true;
                    st.wheel_open = false;
                    st.wheel_down_time = now;
                    float padR = 118.0f * ui_scale;
                    st.wheel_cx = std::clamp(ts.x, padR, (float)m.width - padR);
                    st.wheel_cy = std::clamp(ts.y, padR + 24.0f * ui_scale, (float)m.height - padR - 24.0f * ui_scale);
                    st.wheel_finger_x = ts.x;
                    st.wheel_finger_y = ts.y;
                    st.wheel_hover_idx = st.crop_mode_idx;
                } else if (ts.down && st.wheel_holding) {
                    st.wheel_finger_x = ts.x;
                    st.wheel_finger_y = ts.y;
                    float dist = std::hypot(ts.x - st.wheel_cx, ts.y - st.wheel_cy);
                    if ((now - st.wheel_down_time) >= 0.14 || dist >= 18.0f * ui_scale) {
                        st.wheel_open = true;
                    }
                    if (st.wheel_open && dist >= 24.0f * ui_scale) {
                        float deg = std::atan2(ts.y - st.wheel_cy, ts.x - st.wheel_cx) * 180.0f / 3.14159265f;
                        // Top: [-150, -30), Bottom-Right: [-30, 90), Bottom-Left: [90, 180] U [-180, -150)
                        if (deg >= -150.0f && deg < -30.0f) st.wheel_hover_idx = 0;
                        else if (deg >= -30.0f && deg < 90.0f) st.wheel_hover_idx = 1;
                        else st.wheel_hover_idx = 2;
                    }
                } else if (!ts.down && st.wheel_holding) {
                    bool wasWheel = st.wheel_open;
                    st.wheel_holding = false;
                    st.wheel_open = false;
                    if (wasWheel) {
                        st.crop_mode_idx = st.wheel_hover_idx;
                    }
                    st.crop_hint = kCropHints[st.crop_mode_idx];
                    st.mode = UIMode::Crop;
                    curMode = UIMode::Crop;
                }
                if (st.wheel_holding) suppressImGuiMouse = true;
            }

            // 3. Floating Ball Drag & Tap
            if (curMode == UIMode::Ball) {
                if (ts.down && !prev_touch_down && ts.captured_by_ui) {
                    st.ball_dragging = true;
                    st.ball_moved = false;
                    st.ball_drag_start_x = ts.x;
                    st.ball_drag_start_y = ts.y;
                    st.ball_orig_x = st.ball_x;
                    st.ball_orig_y = st.ball_y;
                } else if (ts.down && st.ball_dragging) {
                    float dx = ts.x - st.ball_drag_start_x;
                    float dy = ts.y - st.ball_drag_start_y;
                    if (std::hypot(dx, dy) > 12.0f * ui_scale) st.ball_moved = true;
                    st.ball_x = std::clamp(st.ball_orig_x + dx, st.ball_r * 0.5f, (float)m.width - st.ball_r * 0.5f);
                    st.ball_y = std::clamp(st.ball_orig_y + dy, st.ball_r * 1.6f, (float)m.height - st.ball_r * 2.0f);
                    st.ball_target_x = st.ball_x;
                } else if (!ts.down && st.ball_dragging) {
                    st.ball_dragging = false;
                    if (!st.ball_moved) {
                        st.mode = UIMode::Panel;
                        curMode = UIMode::Panel;
                        RefreshStatusAsync(&st);
                    } else {
                        float edgeOffset = st.hosting_active ? (st.ball_r * 0.72f) : (st.ball_r * 0.94f);
                        st.ball_target_x = (st.ball_x < m.width * 0.5f) ? edgeOffset : ((float)m.width - edgeOffset);
                    }
                }
                if (!st.ball_dragging) {
                    float edgeOffset = st.hosting_active ? (st.ball_r * 0.72f) : (st.ball_r * 0.94f);
                    st.ball_target_x = (st.ball_target_x < m.width * 0.5f) ? edgeOffset : ((float)m.width - edgeOffset);
                    st.ball_x += (st.ball_target_x - st.ball_x) * std::min(1.0f, dt * 16.0f);
                }
            }
            // 4. Screen Crop Drag
            else if (curMode == UIMode::Crop && !hideForCrop) {
                if (ts.down && !prev_touch_down) {
                    float pillW = 240.0f * ui_scale, pillH = 44.0f * ui_scale;
                    float pillX = ((float)m.width - pillW) * 0.5f, pillY = 42.0f * ui_scale;
                    if (ts.x >= pillX && ts.x <= pillX + pillW && ts.y >= pillY && ts.y <= pillY + pillH) {
                        st.crop_dragging = false;
                        st.mode = UIMode::Panel;
                        curMode = UIMode::Panel;
                    } else {
                        st.crop_dragging = true;
                        st.crop_x0 = st.crop_x1 = ts.x;
                        st.crop_y0 = st.crop_y1 = ts.y;
                    }
                } else if (ts.down && st.crop_dragging) {
                    st.crop_x1 = ts.x;
                    st.crop_y1 = ts.y;
                } else if (!ts.down && st.crop_dragging) {
                    st.crop_dragging = false;
                    float x0 = std::min(st.crop_x0, st.crop_x1);
                    float y0 = std::min(st.crop_y0, st.crop_y1);
                    float cw = std::abs(st.crop_x1 - st.crop_x0);
                    float ch = std::abs(st.crop_y1 - st.crop_y0);
                    if (cw >= 24.0f * ui_scale && ch >= 24.0f * ui_scale && m.width > 0 && m.height > 0) {
                        // IMMEDIATELY release screen touch control & infer in background!
                        UIMode nextMode = MinimizedModeLocked(st);
                        st.mode = nextMode;
                        curMode = nextMode;
                        st.hide_one_frame_for_crop = true;
                        st.hide_crop_until = now + 0.8;
                        hideForCrop = true;
                        triggerCropAnalyze = true;
                        cropNormX = x0 / m.width;
                        cropNormY = y0 / m.height;
                        cropNormW = cw / m.width;
                        cropNormH = ch / m.height;
                        cropActionToRun = kCropActions[st.crop_mode_idx];
                        cropTargetLang = kTargetLangs[std::clamp(st.prefs.target_lang_idx, 0, kLangCount - 1)];
                    } else {
                        st.toast_msg = "框选区域过小，请重新拖动或按音量下取消";
                        st.toast_until = now + 2.2;
                    }
                }
            }
        }

        if (savePrefsNow) {
            ThemeEngine::SavePrefs(curPrefs);
        }
        if (triggerCropAnalyze) {
            RunCropAnalyzeAsync(&st, cropNormX, cropNormY, cropNormW, cropNormH, cropActionToRun, cropTargetLang);
        }
        prev_touch_down = ts.down;

        // Feed touch to Dear ImGui
        io.DisplaySize = ImVec2((float)m.width, (float)m.height);
        io.DeltaTime = dt;
        if (curMode == UIMode::Panel && !hideForCrop && !suppressImGuiMouse) {
            io.AddMousePosEvent(ts.x, ts.y);
            io.AddMouseButtonEvent(0, ts.down && ts.captured_by_ui);
        } else {
            io.AddMouseButtonEvent(0, false);
        }

        // Pump GL texture uploads (brush FBO + downloaded HTTP images)
        brush.UpdateTextureIfDirty();
        imgCache.PumpUploads();

        win.BeginFrame();
        ImGui_ImplOpenGL3_NewFrame();
        ImGui::NewFrame();

        // 1. Live PC-to-phone Brush FBO layer in background
        if (!hideForCrop && brush.HasStrokes() && brush.TextureID() != 0) {
            ImGui::GetBackgroundDrawList()->AddImage(
                (ImTextureID)(intptr_t)brush.TextureID(),
                ImVec2(0.0f, 0.0f),
                ImVec2((float)m.width, (float)m.height),
                ImVec2(0.0f, 1.0f),
                ImVec2(1.0f, 0.0f)
            );
        }

        // 2. Render active UI Mode
        if (!hideForCrop && curMode == UIMode::Ball) {
            float bx, by, br;
            bool hostOn, pcOn, busyNow;
            {
                std::lock_guard<std::mutex> lk(st.mu);
                bx = st.ball_x; by = st.ball_y; br = st.ball_r;
                hostOn = st.hosting_active; pcOn = st.pc_online; busyNow = st.busy_task;
            }
            ImDrawList* dl = ImGui::GetForegroundDrawList();
            ImU32 bgCol = ToCol32(pal.win_bg, 0.94f);
            ImU32 ringCol = busyNow ? IM_COL32(245, 158, 11, 255)
                                    : (hostOn ? IM_COL32(16, 185, 129, 255)
                                              : (pcOn ? ToCol32(pal.accent) : ToCol32(pal.text_muted)));
            if (hostOn || busyNow) {
                float pulse = 0.5f + 0.5f * std::sin((float)now * (busyNow ? 7.0f : 4.5f));
                ImU32 pulseCol = busyNow
                    ? IM_COL32(245, 158, 11, (int)(80 + 100 * pulse))
                    : IM_COL32(16, 185, 129, (int)(70 + 80 * pulse));
                dl->AddCircle(ImVec2(bx, by), br + (3.0f + 4.0f * pulse) * ui_scale, pulseCol, 36, 2.5f * ui_scale);
            }
            dl->AddCircleFilled(ImVec2(bx, by + 3.0f * ui_scale), br + 2.0f, ToCol32(pal.shadow_col, 0.45f), 36);
            dl->AddCircleFilled(ImVec2(bx, by), br, bgCol, 36);
            dl->AddCircle(ImVec2(bx, by), br, ringCol, 36, 2.6f * ui_scale);
            if (curPrefs.style == ThemeStyle::AppleGlass) {
                dl->AddCircle(ImVec2(bx, by), br - 2.0f, IM_COL32(255, 255, 255, 95), 36, 1.2f);
            }
            const char* lbl = busyNow ? "推理" : (hostOn ? "托管" : "QA");
            ImVec2 tsz = ImGui::CalcTextSize(lbl);
            dl->AddText(ImVec2(bx - tsz.x * 0.5f, by - tsz.y * 0.5f), ToCol32(pal.text), lbl);
            dl->AddCircleFilled(ImVec2(bx + br * 0.62f, by - br * 0.62f), 4.5f * ui_scale, ringCol, 16);
        }
        else if (!hideForCrop && curMode == UIMode::Crop) {
            ImDrawList* dl = ImGui::GetForegroundDrawList();
            bool dragging;
            float x0, y0, x1, y1;
            std::string hint;
            {
                std::lock_guard<std::mutex> lk(st.mu);
                dragging = st.crop_dragging;
                x0 = std::min(st.crop_x0, st.crop_x1);
                y0 = std::min(st.crop_y0, st.crop_y1);
                x1 = std::max(st.crop_x0, st.crop_x1);
                y1 = std::max(st.crop_y0, st.crop_y1);
                hint = st.crop_hint;
            }
            ImU32 dim = IM_COL32(0, 0, 0, 115);
            if (!dragging || (x1 - x0) < 4.0f || (y1 - y0) < 4.0f) {
                dl->AddRectFilled(ImVec2(0, 0), ImVec2((float)m.width, (float)m.height), dim);
            } else {
                dl->AddRectFilled(ImVec2(0, 0), ImVec2((float)m.width, y0), dim);
                dl->AddRectFilled(ImVec2(0, y1), ImVec2((float)m.width, (float)m.height), dim);
                dl->AddRectFilled(ImVec2(0, y0), ImVec2(x0, y1), dim);
                dl->AddRectFilled(ImVec2(x1, y0), ImVec2((float)m.width, y1), dim);
                dl->AddRect(ImVec2(x0, y0), ImVec2(x1, y1), ToCol32(pal.accent), 4.0f * ui_scale, 0, 3.0f * ui_scale);
            }
            float pillW = 264.0f * ui_scale, pillH = 44.0f * ui_scale;
            float pillX = ((float)m.width - pillW) * 0.5f, pillY = 42.0f * ui_scale;
            dl->AddRectFilled(ImVec2(pillX, pillY), ImVec2(pillX + pillW, pillY + pillH), ToCol32(pal.win_bg, 0.94f), 22.0f * ui_scale);
            dl->AddRect(ImVec2(pillX, pillY), ImVec2(pillX + pillW, pillY + pillH), ToCol32(pal.accent, 0.7f), 22.0f * ui_scale, 0, 1.4f);
            ImVec2 hsz = ImGui::CalcTextSize(hint.c_str());
            dl->AddText(ImVec2(((float)m.width - hsz.x) * 0.5f, pillY + (pillH - hsz.y) * 0.5f), ToCol32(pal.text), hint.c_str());
        }
        else if (!hideForCrop && curMode == UIMode::Panel) {
            bool pcOn, hostOn, hostWait, busy, showSettings, showResult, isThinking, thinkExpanded;
            int cropIdx, actIdx, langIdx;
            float pAnim, sAnim, rAnim, tAnim;
            std::string srvName, resAction, resReasoning, resAnswer;
            std::vector<ProviderItem> provs;
            {
                std::lock_guard<std::mutex> lk(st.mu);
                pcOn = st.pc_online;
                hostOn = st.hosting_active;
                hostWait = st.hosting_waiting;
                busy = st.busy_task;
                showSettings = st.show_settings;
                showResult = st.show_result;
                isThinking = st.is_thinking;
                thinkExpanded = st.thinking_expanded;
                cropIdx = st.crop_mode_idx;
                actIdx = st.active_provider;
                langIdx = st.prefs.target_lang_idx;
                pAnim = st.panel_anim;
                sAnim = st.settings_anim;
                rAnim = st.result_anim;
                tAnim = st.thinking_anim;
                srvName = st.server_name;
                resAction = st.result_action;
                resReasoning = st.result_reasoning;
                resAnswer = st.result_answer;
                provs = st.providers;
            }

            // ===== A. MINIMAL MAIN PANEL =====
            float pw = std::min((float)m.width * 0.88f, 360.0f * ui_scale);
            ImGui::PushStyleVar(ImGuiStyleVar_Alpha, std::clamp(pAnim, 0.1f, 1.0f));
            ImGui::SetNextWindowPos(ImVec2(st.panel_box.x, st.panel_box.y), ImGuiCond_FirstUseEver);
            ImGui::SetNextWindowSize(ImVec2(pw, 0), ImGuiCond_Always);
            ImGuiWindowFlags mainFlags = ImGuiWindowFlags_NoCollapse | ImGuiWindowFlags_NoResize | ImGuiWindowFlags_NoTitleBar;

            if (ImGui::Begin("QuickAgentMain", nullptr, mainFlags)) {
                ImVec2 wp = ImGui::GetWindowPos();
                ImVec2 ws = ImGui::GetWindowSize();
                theme.DrawWindowChrome(ImGui::GetBackgroundDrawList(), wp, ImVec2(wp.x + ws.x, wp.y + ws.y), ui_scale, pAnim);
                {
                    std::lock_guard<std::mutex> lk(st.mu);
                    st.panel_box = {
                        std::clamp(wp.x, 0.0f, std::max(0.0f, (float)m.width - ws.x)),
                        std::clamp(wp.y, 0.0f, std::max(0.0f, (float)m.height - ws.y)),
                        ws.x, ws.y
                    };
                }

                // Compact Header: Title + Status Dot + [设置] + [收起/隐藏]
                ImVec4 dotCol = hostOn ? ImVec4(0.06f, 0.73f, 0.51f, 1.0f)
                                       : (pcOn ? pal.accent : pal.text_muted);
                ImGui::TextColored(dotCol, "●");
                ImGui::SameLine(0, 6.0f * ui_scale);
                ImGui::TextUnformatted("QuickAgent");
                float setBtnW = 58.0f * ui_scale;
                float minBtnW = 68.0f * ui_scale;
                float rightX = ws.x - (setBtnW + minBtnW + ImGui::GetStyle().ItemSpacing.x + ImGui::GetStyle().WindowPadding.x);
                ImGui::SameLine(rightX);
                if (showSettings) {
                    ImGui::PushStyleColor(ImGuiCol_Button, pal.accent);
                    ImGui::PushStyleColor(ImGuiCol_Text, ImVec4(1, 1, 1, 1));
                }
                if (ImGui::Button("设置", ImVec2(setBtnW, 0))) {
                    std::lock_guard<std::mutex> lk(st.mu);
                    st.show_settings = !st.show_settings;
                    if (st.show_settings) st.show_result = false;
                }
                if (showSettings) ImGui::PopStyleColor(2);
                ImGui::SameLine();
                if (ImGui::Button(curPrefs.floating_ball_mode ? "悬浮球" : "隐藏", ImVec2(minBtnW, 0))) {
                    std::lock_guard<std::mutex> lk(st.mu);
                    st.show_settings = false;
                    st.mode = MinimizedModeLocked(st);
                }

                float fullW = ImGui::GetContentRegionAvail().x;

                // 1. Quick Model / Provider Dropdown (kept directly on main panel!)
                bool isComboOpen = false;
                if (!provs.empty()) {
                    if (actIdx < 0 || actIdx >= (int)provs.size()) actIdx = 0;
                    std::string preview = provs[actIdx].name + " · " + provs[actIdx].model;
                    ImGui::SetNextItemWidth(fullW);
                    if (ImGui::BeginCombo("##quick_prov", preview.c_str())) {
                        isComboOpen = true;
                        for (int i = 0; i < (int)provs.size(); ++i) {
                            std::string lbl = provs[i].name + " · " + provs[i].model + "##qp" + std::to_string(i);
                            bool sel = (i == actIdx);
                            if (ImGui::Selectable(lbl.c_str(), sel)) {
                                {
                                    std::lock_guard<std::mutex> lk(st.mu);
                                    st.active_provider = i;
                                }
                                std::thread([i]() {
                                    nlohmann::json out;
                                    std::string err;
                                    AgentIPC::HttpJson("POST", "/local/providers/active", nlohmann::json{{"active", i}}.dump(), out, err, 4);
                                }).detach();
                            }
                            if (sel) ImGui::SetItemDefaultFocus();
                        }
                        ImGui::EndCombo();
                    }
                } else {
                    ImGui::TextDisabled("○ 尚未同步模型，点右侧「设置」可双向同步");
                }
                {
                    std::lock_guard<std::mutex> lk(st.mu);
                    st.combo_open = isComboOpen;
                }

                // 2. Quick Pair PC & Hosting row
                float halfW = (fullW - ImGui::GetStyle().ItemSpacing.x) * 0.5f;
                if (pcOn) {
                    std::string pairLbl = "已连 · " + (srvName.empty() ? "电脑" : srvName.substr(0, 10));
                    if (ImGui::Button(pairLbl.c_str(), ImVec2(halfW, 0))) {
                        TriggerPairAsync(&st);
                    }
                } else {
                    if (ImGui::Button("快速配对电脑", ImVec2(halfW, 0))) {
                        TriggerPairAsync(&st);
                    }
                }
                ImGui::SameLine();
                if (hostOn) {
                    ImGui::PushStyleColor(ImGuiCol_Button, ImVec4(0.84f, 0.22f, 0.26f, 1.0f));
                    ImGui::PushStyleColor(ImGuiCol_Text, ImVec4(1, 1, 1, 1));
                    if (ImGui::Button("退出托管", ImVec2(halfW, 0))) {
                        StopHostingAsync(&st, &brush);
                    }
                    ImGui::PopStyleColor(2);
                } else {
                    ImVec4 hCol = hostWait ? ImVec4(0.85f, 0.52f, 0.06f, 1.0f) : ImVec4(0.06f, 0.65f, 0.46f, 1.0f);
                    ImGui::PushStyleColor(ImGuiCol_Button, hCol);
                    ImGui::PushStyleColor(ImGuiCol_Text, ImVec4(1, 1, 1, 1));
                    if (ImGui::Button(hostWait ? "等待同意..." : "电脑托管", ImVec2(halfW, 0)) && !hostWait) {
                        RequestHostingAsync(&st, m.width, m.height);
                    }
                    ImGui::PopStyleColor(2);
                }

                // 3. Single Hero [框选] Button (Hold -> Radial Wheel to pick 解题 / 翻译 / 传电脑!)
                ImGui::PushStyleColor(ImGuiCol_Button, pal.accent);
                ImGui::PushStyleColor(ImGuiCol_ButtonHovered, ImVec4(std::min(1.0f, pal.accent.x + 0.08f), std::min(1.0f, pal.accent.y + 0.08f), std::min(1.0f, pal.accent.z + 0.08f), 1.0f));
                ImGui::PushStyleColor(ImGuiCol_Text, ImVec4(1.0f, 1.0f, 1.0f, 1.0f));
                std::string cropBtnTitle = std::string("框选 · ") + kCropLabels[cropIdx];
                if (cropIdx == 1) {
                    cropBtnTitle += std::string(" [") + kTargetLangs[langIdx] + "]";
                }
                ImGui::Button(cropBtnTitle.c_str(), ImVec2(fullW, 50.0f * ui_scale));
                ImVec2 bMin = ImGui::GetItemRectMin();
                ImVec2 bMax = ImGui::GetItemRectMax();
                ImGui::PopStyleColor(3);
                {
                    std::lock_guard<std::mutex> lk(st.mu);
                    st.crop_btn_box = {bMin.x, bMin.y, bMax.x - bMin.x, bMax.y - bMin.y};
                }
                ImGui::TextDisabled("按住【框选】呼出轮盘切换：解题 / 翻译 / 传电脑");

                // Compact button to toggle Result window when a result exists or task is running
                if (busy || !resAnswer.empty() || !resReasoning.empty()) {
                    std::string resBtn = busy
                        ? (showResult ? "● 后台推理中（点击隐藏结果窗）" : "● 后台推理中 · 点击查看实时进度")
                        : (showResult ? "收起结果窗口" : "查看上次解题 / 翻译结果");
                    if (ImGui::Button(resBtn.c_str(), ImVec2(fullW, 0))) {
                        std::lock_guard<std::mutex> lk(st.mu);
                        st.show_result = !st.show_result;
                    }
                }
            }
            ImGui::End();
            ImGui::PopStyleVar();

            // ===== B. DEDICATED SETTINGS WINDOW =====
            if (showSettings) {
                float sw = std::min((float)m.width * 0.90f, 372.0f * ui_scale);
                ImGui::PushStyleVar(ImGuiStyleVar_Alpha, std::clamp(sAnim, 0.1f, 1.0f));
                ImGui::SetNextWindowPos(ImVec2(((float)m.width - sw) * 0.5f, st.panel_box.y + st.panel_box.h + 14.0f * ui_scale), ImGuiCond_Appearing);
                ImGui::SetNextWindowSize(ImVec2(sw, 0), ImGuiCond_Always);
                if (ImGui::Begin("QuickAgentSettings", nullptr, mainFlags)) {
                    ImVec2 sp = ImGui::GetWindowPos();
                    ImVec2 ss = ImGui::GetWindowSize();
                    theme.DrawWindowChrome(ImGui::GetBackgroundDrawList(), sp, ImVec2(sp.x + ss.x, sp.y + ss.y), ui_scale, sAnim);
                    {
                        std::lock_guard<std::mutex> lk(st.mu);
                        st.settings_box = {sp.x, sp.y, ss.x, ss.y};
                    }

                    ImGui::TextColored(pal.accent, "● 外观与功能设置");
                    float closeW = 58.0f * ui_scale;
                    ImGui::SameLine(ss.x - closeW - ImGui::GetStyle().WindowPadding.x);
                    if (ImGui::Button("关闭", ImVec2(closeW, 0))) {
                        std::lock_guard<std::mutex> lk(st.mu);
                        st.show_settings = false;
                    }
                    ImGui::Separator();

                    float sFull = ImGui::GetContentRegionAvail().x;
                    float sHalf = (sFull - ImGui::GetStyle().ItemSpacing.x) * 0.5f;
                    float sThird = (sFull - ImGui::GetStyle().ItemSpacing.x * 2.0f) / 3.0f;
                    bool prefsDirty = false;
                    ThemePrefs edited = curPrefs;

                    // 1. Light / Dark Mode
                    ImGui::TextDisabled("明暗主题");
                    auto drawChoiceBtn = [&](const char* lbl, bool active, float w) -> bool {
                        if (active) {
                            ImGui::PushStyleColor(ImGuiCol_Button, pal.accent);
                            ImGui::PushStyleColor(ImGuiCol_Text, ImVec4(1, 1, 1, 1));
                        }
                        bool clicked = ImGui::Button(lbl, ImVec2(w, 0));
                        if (active) ImGui::PopStyleColor(2);
                        return clicked;
                    };

                    if (drawChoiceBtn("暗色模式", edited.dark_mode, sHalf) && !edited.dark_mode) {
                        edited.dark_mode = true;
                        prefsDirty = true;
                    }
                    ImGui::SameLine();
                    if (drawChoiceBtn("浅色模式", !edited.dark_mode, sHalf) && edited.dark_mode) {
                        edited.dark_mode = false;
                        prefsDirty = true;
                    }

                    // 2. Theme Style (Apple Liquid Glass / Material / MIUI)
                    ImGui::TextDisabled("界面风格（支持动态平滑切换）");
                    if (drawChoiceBtn("Apple 液态玻璃", edited.style == ThemeStyle::AppleGlass, sThird)) {
                        edited.style = ThemeStyle::AppleGlass;
                        prefsDirty = true;
                    }
                    ImGui::SameLine();
                    if (drawChoiceBtn("Material", edited.style == ThemeStyle::Material3, sThird)) {
                        edited.style = ThemeStyle::Material3;
                        prefsDirty = true;
                    }
                    ImGui::SameLine();
                    if (drawChoiceBtn("MIUI 风格", edited.style == ThemeStyle::MIUI, sThird)) {
                        edited.style = ThemeStyle::MIUI;
                        prefsDirty = true;
                    }

                    // 3. Accent Color Swatches + Fine Sliders
                    ImGui::TextDisabled("主题强调配色");
                    float chipSize = 30.0f * ui_scale;
                    for (int i = 0; i < (int)(sizeof(kAccentPresets) / sizeof(kAccentPresets[0])); ++i) {
                        if (i > 0) ImGui::SameLine(0, 8.0f * ui_scale);
                        const auto& ap = kAccentPresets[i];
                        bool isCur = std::fabs(edited.accent_r - ap.r) < 0.03f &&
                                     std::fabs(edited.accent_g - ap.g) < 0.03f &&
                                     std::fabs(edited.accent_b - ap.b) < 0.03f;
                        ImVec2 p = ImGui::GetCursorScreenPos();
                        ImGui::PushID(i + 300);
                        if (ImGui::InvisibleButton("##swatch", ImVec2(chipSize, chipSize))) {
                            edited.accent_r = ap.r;
                            edited.accent_g = ap.g;
                            edited.accent_b = ap.b;
                            prefsDirty = true;
                        }
                        ImGui::PopID();
                        ImDrawList* dl = ImGui::GetWindowDrawList();
                        ImVec2 cc(p.x + chipSize * 0.5f, p.y + chipSize * 0.5f);
                        dl->AddCircleFilled(cc, chipSize * 0.44f, IM_COL32((int)(ap.r * 255), (int)(ap.g * 255), (int)(ap.b * 255), 255), 24);
                        if (isCur) {
                            dl->AddCircle(cc, chipSize * 0.50f, ToCol32(pal.text), 24, 2.2f);
                        }
                    }

                    // 4. Floating Ball vs Volume-Key Hidden Mode (Two-way exclusive)
                    ImGui::Separator();
                    ImGui::TextDisabled("呼出与隐藏方式（二选一）");
                    if (drawChoiceBtn("● 悬浮球模式", edited.floating_ball_mode, sHalf) && !edited.floating_ball_mode) {
                        edited.floating_ball_mode = true;
                        prefsDirty = true;
                        SetToast(st, "已切换为悬浮球模式：收起显示边缘悬浮球", 2.4);
                    }
                    ImGui::SameLine();
                    if (drawChoiceBtn("● 音量键隐藏模式", !edited.floating_ball_mode, sHalf) && edited.floating_ball_mode) {
                        edited.floating_ball_mode = false;
                        prefsDirty = true;
                        SetToast(st, "已切换为音量键隐藏模式：音量+呼出，音量-完全隐藏", 2.6);
                    }

                    // 5. Sync / Brush / Exit Controls
                    ImGui::Separator();
                    if (ImGui::Button("双向同步电脑配置", ImVec2(sHalf, 0))) {
                        SyncProvidersAsync(&st);
                    }
                    ImGui::SameLine();
                    if (ImGui::Button("清空屏幕画笔", ImVec2(sHalf, 0))) {
                        brush.Clear();
                        SetToast(st, "已清除屏幕笔迹");
                    }
                    ImGui::PushStyleColor(ImGuiCol_Button, ImVec4(0.68f, 0.16f, 0.20f, 1.0f));
                    ImGui::PushStyleColor(ImGuiCol_Text, ImVec4(1, 1, 1, 1));
                    if (ImGui::Button("退出 QuickAgent 助手", ImVec2(sFull, 0))) {
                        CancelCropAnalyzeAsync(&st, "");
                        if (hostOn) StopHostingAsync(&st, &brush);
                        g_running.store(false);
                    }
                    ImGui::PopStyleColor(2);
                    ImGui::TextDisabled(edited.floating_ball_mode
                        ? "音量+展开/收起 · 音量-取消推理 · 长按音量-1秒急停"
                        : "音量+呼出面板 · 音量-完全隐藏 · 长按音量-1秒急停");

                    if (prefsDirty) {
                        {
                            std::lock_guard<std::mutex> lk(st.mu);
                            st.prefs = edited;
                        }
                        ThemeEngine::SavePrefs(edited);
                    }
                }
                ImGui::End();
                ImGui::PopStyleVar();
            } else {
                std::lock_guard<std::mutex> lk(st.mu);
                st.settings_box = {};
            }

            // ===== C. RESIZABLE SOLVE & TRANSLATE RESULT WINDOW =====
            if (showResult) {
                float rw, rh, rx, ry;
                {
                    std::lock_guard<std::mutex> lk(st.mu);
                    rw = st.res_w; rh = st.res_h; rx = st.res_x; ry = st.res_y;
                }
                ImGui::PushStyleVar(ImGuiStyleVar_Alpha, std::clamp(rAnim, 0.1f, 1.0f));
                ImGui::SetNextWindowPos(ImVec2(rx, ry), ImGuiCond_Always);
                ImGui::SetNextWindowSize(ImVec2(rw, rh), ImGuiCond_Always);
                ImGuiWindowFlags resFlags = ImGuiWindowFlags_NoCollapse | ImGuiWindowFlags_NoResize | ImGuiWindowFlags_NoTitleBar | ImGuiWindowFlags_NoMove;

                if (ImGui::Begin("QuickAgentResult", nullptr, resFlags)) {
                    ImVec2 rp = ImGui::GetWindowPos();
                    ImVec2 rs = ImGui::GetWindowSize();
                    theme.DrawWindowChrome(ImGui::GetBackgroundDrawList(), rp, ImVec2(rp.x + rs.x, rp.y + rs.y), ui_scale, rAnim);
                    float gripSz = 34.0f * ui_scale;
                    {
                        std::lock_guard<std::mutex> lk(st.mu);
                        st.result_box = {rp.x, rp.y, rs.x, rs.y};
                        st.resize_grip_box = {rp.x + rs.x - gripSz, rp.y + rs.y - gripSz, gripSz, gripSz};
                    }

                    // Draggable Result Window Header (keeps content area dedicated to smooth scrolling!)
                    bool isTrans = (resAction == "translate");
                    const char* winTitle = isTrans ? "翻译结果" : (resAction == "upload_only" ? "上传结果" : "解题过程与答案");
                    ImVec2 hdrPos = ImGui::GetCursorScreenPos();
                    ImGui::TextColored(pal.accent, "● %s", winTitle);
                    if (busy) {
                        ImGui::SameLine();
                        ImGui::TextColored(ImVec4(0.96f, 0.62f, 0.05f, 1.0f), isThinking ? "(思考中...)" : "(流式生成中...)");
                    }
                    float closeBtnW = 54.0f * ui_scale;
                    ImGui::SameLine(rs.x - closeBtnW - ImGui::GetStyle().WindowPadding.x);
                    if (ImGui::Button("关闭##res", ImVec2(closeBtnW, 0))) {
                        std::lock_guard<std::mutex> lk(st.mu);
                        st.show_result = false;
                    }
                    // Allow dragging the top header area to reposition the result window
                    if (ImGui::IsMouseDragging(0, 4.0f) && !st.resizing_result &&
                        io.MousePos.x >= rp.x && io.MousePos.x <= rp.x + rs.x - closeBtnW - 18.0f * ui_scale &&
                        io.MousePos.y >= rp.y && io.MousePos.y <= hdrPos.y + 38.0f * ui_scale) {
                        std::lock_guard<std::mutex> lk(st.mu);
                        st.res_x = std::clamp(st.res_x + io.MouseDelta.x, 0.0f, std::max(0.0f, (float)m.width - rs.x));
                        st.res_y = std::clamp(st.res_y + io.MouseDelta.y, 0.0f, std::max(0.0f, (float)m.height - rs.y));
                    }

                    float rFull = ImGui::GetContentRegionAvail().x;
                    if (busy) {
                        ImGui::PushStyleColor(ImGuiCol_Button, ImVec4(0.84f, 0.24f, 0.20f, 1.0f));
                        ImGui::PushStyleColor(ImGuiCol_Text, ImVec4(1, 1, 1, 1));
                        if (ImGui::Button("停止当前任务（按音量下可急停）", ImVec2(rFull, 0))) {
                            CancelCropAnalyzeAsync(&st, "已手动停止任务");
                        }
                        ImGui::PopStyleColor(2);
                    }

                    // Translation Mode: Multi-Language Scroll Wheel + Direct Simulated Input!
                    if (isTrans) {
                        ImGui::TextDisabled("英/外文→自动转中文 · 中文→滚轮选多国语言：");
                        float stepW = 36.0f * ui_scale;
                        float wheelW = rFull - stepW * 2.0f - ImGui::GetStyle().ItemSpacing.x * 2.0f;
                        int newLang = langIdx;
                        if (ImGui::Button("◀##lw", ImVec2(stepW, 0))) {
                            newLang = (langIdx + kLangCount - 1) % kLangCount;
                        }
                        ImGui::SameLine();

                        // Visual 3-slot animated wheel tumbler!
                        ImVec2 wp0 = ImGui::GetCursorScreenPos();
                        float wheelH = ImGui::GetFrameHeight();
                        ImDrawList* dl = ImGui::GetWindowDrawList();
                        dl->AddRectFilled(wp0, ImVec2(wp0.x + wheelW, wp0.y + wheelH), ToCol32(pal.card_bg), 10.0f * ui_scale);
                        dl->AddRect(wp0, ImVec2(wp0.x + wheelW, wp0.y + wheelH), ToCol32(pal.accent, 0.5f), 10.0f * ui_scale, 0, 1.2f);

                        int prevL = (langIdx + kLangCount - 1) % kLangCount;
                        int nextL = (langIdx + 1) % kLangCount;
                        ImVec2 szL = ImGui::CalcTextSize(kTargetLangs[prevL]);
                        ImVec2 szC = ImGui::CalcTextSize(kTargetLangDisplay[langIdx]);
                        ImVec2 szR = ImGui::CalcTextSize(kTargetLangs[nextL]);
                        float ty = wp0.y + (wheelH - szC.y) * 0.5f;
                        dl->AddText(ImVec2(wp0.x + 10.0f * ui_scale, ty), ToCol32(pal.text_muted, 0.55f), kTargetLangs[prevL]);
                        dl->AddText(ImVec2(wp0.x + (wheelW - szC.x) * 0.5f, ty), ToCol32(pal.accent), kTargetLangDisplay[langIdx]);
                        dl->AddText(ImVec2(wp0.x + wheelW - szR.x - 10.0f * ui_scale, ty), ToCol32(pal.text_muted, 0.55f), kTargetLangs[nextL]);

                        if (ImGui::InvisibleButton("##lang_wheel_tap", ImVec2(wheelW, wheelH))) {
                            newLang = (langIdx + 1) % kLangCount;
                        }
                        ImGui::SameLine();
                        if (ImGui::Button("▶##rw", ImVec2(stepW, 0))) {
                            newLang = (langIdx + 1) % kLangCount;
                        }

                        if (newLang != langIdx) {
                            ThemePrefs saved;
                            {
                                std::lock_guard<std::mutex> lk(st.mu);
                                st.prefs.target_lang_idx = newLang;
                                saved = st.prefs;
                            }
                            ThemeEngine::SavePrefs(saved);
                            if (!busy) {
                                RunRetranslateAsync(&st, kTargetLangs[newLang]);
                            }
                        }

                        // Action buttons: Direct Simulated Input & Retranslate!
                        float actW = (rFull - ImGui::GetStyle().ItemSpacing.x) * 0.5f;
                        ImGui::PushStyleColor(ImGuiCol_Button, ImVec4(0.06f, 0.68f, 0.48f, 1.0f));
                        ImGui::PushStyleColor(ImGuiCol_Text, ImVec4(1, 1, 1, 1));
                        if (ImGui::Button("点击模拟输入", ImVec2(actW, 0)) && !busy && !resAnswer.empty()) {
                            TriggerSimulateInputAsync(&st, resAnswer);
                        }
                        ImGui::PopStyleColor(2);
                        ImGui::SameLine();
                        if (ImGui::Button("按当前语言重译", ImVec2(actW, 0)) && !busy) {
                            RunRetranslateAsync(&st, kTargetLangs[newLang]);
                        }
                    }

                    ImGui::Separator();

                    // Thick-scrollbar scrollable rich content area (supports BOTH thick scrollbar & finger swipe scrolling)
                    float footerReserve = 16.0f * ui_scale;
                    float scrollH = std::max(80.0f * ui_scale, ImGui::GetContentRegionAvail().y - footerReserve);
                    if (ImGui::BeginChild("RichResultScroll", ImVec2(rFull, scrollH), true, ImGuiWindowFlags_AlwaysVerticalScrollbar)) {
                        if (ImGui::IsWindowHovered(ImGuiHoveredFlags_ChildWindows) && ImGui::IsMouseDragging(0, 6.0f)) {
                            float dy = ImGui::GetIO().MouseDelta.y;
                            if (std::fabs(dy) > 0.1f && std::fabs(dy) < 200.0f) {
                                ImGui::SetScrollY(std::clamp(ImGui::GetScrollY() - dy, 0.0f, ImGui::GetScrollMaxY()));
                            }
                        }
                        // Collapsible Thinking Process Section (auto-expands while thinking, auto-collapses when answer starts!)
                        if (!resReasoning.empty()) {
                            std::string thinkHdr = isThinking
                                ? "▼ 思考过程（正在思考...）"
                                : (thinkExpanded ? "▼ 思考过程（已完成 · 点击收起）" : "▶ 思考过程（已完成 · 点击展开）");
                            ImGui::PushStyleColor(ImGuiCol_Button, pal.accent_soft);
                            if (ImGui::Button(thinkHdr.c_str(), ImVec2(ImGui::GetContentRegionAvail().x, 0))) {
                                std::lock_guard<std::mutex> lk(st.mu);
                                st.thinking_expanded = !st.thinking_expanded;
                            }
                            ImGui::PopStyleColor();

                            if (tAnim > 0.03f) {
                                float maxThinkH = 160.0f * ui_scale * tAnim;
                                ImGui::PushStyleColor(ImGuiCol_ChildBg, pal.code_bg);
                                if (ImGui::BeginChild("ThinkBox", ImVec2(ImGui::GetContentRegionAvail().x, maxThinkH), true)) {
                                    ImGui::PushStyleColor(ImGuiCol_Text, pal.text_muted);
                                    ImGui::TextWrapped("%s", resReasoning.c_str());
                                    ImGui::PopStyleColor();
                                    if (isThinking) ImGui::SetScrollHereY(1.0f);
                                }
                                ImGui::EndChild();
                                ImGui::PopStyleColor();
                            }
                            ImGui::Dummy(ImVec2(0, 4.0f * ui_scale));
                        }

                        // Rich Markdown + LaTeX + Matrix + HTTP Image Answer Renderer!
                        RenderRichMarkdown(resAnswer, pal, ui_scale, imgCache);
                    }
                    ImGui::EndChild();

                    // Visual Bottom-Right Resize Grip (◢)
                    ImDrawList* wdl = ImGui::GetWindowDrawList();
                    ImVec2 gBR(rp.x + rs.x - 6.0f * ui_scale, rp.y + rs.y - 6.0f * ui_scale);
                    ImU32 gCol = ToCol32(pal.accent, 0.85f);
                    for (int k = 0; k < 3; ++k) {
                        float off = (float)(k + 1) * 6.0f * ui_scale;
                        wdl->AddLine(ImVec2(gBR.x - off, gBR.y), ImVec2(gBR.x, gBR.y - off), gCol, 2.0f);
                    }
                    ImGui::TextDisabled("拖动右下角调整宽高 · 右侧粗滑条上下滚动");
                }
                ImGui::End();
                ImGui::PopStyleVar();
            } else {
                std::lock_guard<std::mutex> lk(st.mu);
                st.result_box = {};
                st.resize_grip_box = {};
            }

            // ===== D. RADIAL CROP WHEEL OVERLAY ("滚轮轮盘") =====
            float wAnim;
            int wHover;
            float wcx, wcy, wfx, wfy;
            float wSec[3];
            {
                std::lock_guard<std::mutex> lk(st.mu);
                wAnim = st.wheel_anim;
                wHover = st.wheel_hover_idx;
                wcx = st.wheel_cx; wcy = st.wheel_cy;
                wfx = st.wheel_finger_x; wfy = st.wheel_finger_y;
                for (int s = 0; s < 3; ++s) wSec[s] = st.wheel_sector_anim[s];
            }
            if (wAnim > 0.02f) {
                DrawRadialCropWheel(ImGui::GetForegroundDrawList(), ImVec2(wcx, wcy), wAnim, wHover, wSec, ImVec2(wfx, wfy), pal, ui_scale);
            }
        }

        // 3. Animated Floating Toast
        {
            std::string tmsg;
            float tAlpha = 0.0f;
            {
                std::lock_guard<std::mutex> lk(st.mu);
                tmsg = st.toast_msg;
                tAlpha = st.toast_anim;
            }
            if (!tmsg.empty() && tAlpha > 0.02f) {
                ImDrawList* dl = ImGui::GetForegroundDrawList();
                ImVec2 sz = ImGui::CalcTextSize(tmsg.c_str());
                float padX = 16.0f * ui_scale, padY = 10.0f * ui_scale;
                float bw = std::min((float)m.width - 24.0f * ui_scale, sz.x + padX * 2.0f);
                float bh = sz.y + padY * 2.0f;
                float bx = ((float)m.width - bw) * 0.5f;
                float slide = (1.0f - tAlpha) * 20.0f * ui_scale;
                float by = (float)m.height - bh - 72.0f * ui_scale + slide;
                dl->AddRectFilled(ImVec2(bx, by), ImVec2(bx + bw, by + bh), ToCol32(pal.win_bg, 0.94f * tAlpha), 14.0f * ui_scale);
                dl->AddRect(ImVec2(bx, by), ImVec2(bx + bw, by + bh), ToCol32(pal.accent, 0.85f * tAlpha), 14.0f * ui_scale, 0, 1.5f);
                dl->AddText(ImVec2(bx + padX, by + padY), ToCol32(pal.text, tAlpha), tmsg.c_str());
            }
        }

        ImGui::Render();
        ImGui_ImplOpenGL3_RenderDrawData(ImGui::GetDrawData());
        win.EndFrame();

        if (curMode == UIMode::Hidden && !brush.HasStrokes() && st.toast_anim < 0.02f) {
            usleep(45000);
        } else {
            usleep(12000);
        }
    }

    // Release physical touch grab FIRST before any teardown!
    touch.ReleaseGrabNow();
    touch.Stop();
    ipc.StopServer();
    imgCache.ClearAll();
    brush.Destroy();
    ImGui_ImplOpenGL3_Shutdown();
    ImGui::DestroyContext();
    win.Destroy();
    return 0;
}
