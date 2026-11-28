#include "theme_engine.h"

#include <nlohmann/json.hpp>
#include <algorithm>
#include <cmath>
#include <fstream>

namespace {

inline float LerpF(float a, float b, float t) {
    return a + (b - a) * t;
}

inline ImVec4 LerpV4(const ImVec4& a, const ImVec4& b, float t) {
    return ImVec4(LerpF(a.x, b.x, t), LerpF(a.y, b.y, t), LerpF(a.z, b.z, t), LerpF(a.w, b.w, t));
}

inline ImU32 ToCol32(const ImVec4& c, float alpha_mul = 1.0f) {
    return IM_COL32(
        (int)(std::clamp(c.x, 0.0f, 1.0f) * 255.0f),
        (int)(std::clamp(c.y, 0.0f, 1.0f) * 255.0f),
        (int)(std::clamp(c.z, 0.0f, 1.0f) * 255.0f),
        (int)(std::clamp(c.w * alpha_mul, 0.0f, 1.0f) * 255.0f)
    );
}

inline ImVec4 Shift(const ImVec4& c, float delta, float a = -1.0f) {
    return ImVec4(
        std::clamp(c.x + delta, 0.0f, 1.0f),
        std::clamp(c.y + delta, 0.0f, 1.0f),
        std::clamp(c.z + delta, 0.0f, 1.0f),
        a >= 0.0f ? a : c.w
    );
}

} // namespace

ThemePalette ThemeEngine::ComputePalette(const ThemePrefs& p) {
    ThemePalette pal{};
    ImVec4 acc(std::clamp(p.accent_r, 0.05f, 1.0f),
               std::clamp(p.accent_g, 0.05f, 1.0f),
               std::clamp(p.accent_b, 0.05f, 1.0f), 1.0f);
    pal.accent = acc;

    if (p.style == ThemeStyle::AppleGlass) {
        pal.win_rounding  = 24.0f;
        pal.card_rounding = 16.0f;
        pal.btn_rounding  = 15.0f;
        pal.border_size   = 1.25f;
        if (p.dark_mode) {
            pal.win_bg           = ImVec4(0.086f, 0.102f, 0.145f, 0.80f);
            pal.card_bg          = ImVec4(0.155f, 0.180f, 0.245f, 0.62f);
            pal.code_bg          = ImVec4(0.055f, 0.068f, 0.100f, 0.78f);
            pal.math_bg          = ImVec4(acc.x * 0.20f + 0.08f, acc.y * 0.20f + 0.10f, acc.z * 0.20f + 0.15f, 0.62f);
            pal.border           = ImVec4(0.75f, 0.84f, 1.00f, 0.28f);
            pal.specular_top     = ImVec4(1.00f, 1.00f, 1.00f, 0.20f);
            pal.text             = ImVec4(0.96f, 0.98f, 1.00f, 1.00f);
            pal.text_muted       = ImVec4(0.68f, 0.74f, 0.86f, 0.92f);
            pal.accent_soft      = ImVec4(acc.x, acc.y, acc.z, 0.26f);
            pal.button           = ImVec4(0.22f, 0.26f, 0.36f, 0.68f);
            pal.button_hover     = ImVec4(0.30f, 0.36f, 0.48f, 0.80f);
            pal.button_active    = ImVec4(acc.x, acc.y, acc.z, 0.88f);
            pal.scrollbar_bg     = ImVec4(1.0f, 1.0f, 1.0f, 0.07f);
            pal.scrollbar_grab   = ImVec4(0.82f, 0.88f, 1.0f, 0.42f);
            pal.scrollbar_active = ImVec4(acc.x, acc.y, acc.z, 0.88f);
            pal.shadow_col       = ImVec4(0.0f, 0.0f, 0.0f, 0.40f);
        } else {
            pal.win_bg           = ImVec4(0.965f, 0.976f, 0.996f, 0.86f);
            pal.card_bg          = ImVec4(1.000f, 1.000f, 1.000f, 0.74f);
            pal.code_bg          = ImVec4(0.910f, 0.932f, 0.968f, 0.86f);
            pal.math_bg          = ImVec4(acc.x * 0.12f + 0.88f, acc.y * 0.12f + 0.90f, acc.z * 0.12f + 0.94f, 0.80f);
            pal.border           = ImVec4(0.55f, 0.65f, 0.82f, 0.40f);
            pal.specular_top     = ImVec4(1.00f, 1.00f, 1.00f, 0.72f);
            pal.text             = ImVec4(0.07f, 0.10f, 0.16f, 1.00f);
            pal.text_muted       = ImVec4(0.36f, 0.42f, 0.54f, 0.96f);
            pal.accent_soft      = ImVec4(acc.x, acc.y, acc.z, 0.18f);
            pal.button           = ImVec4(0.88f, 0.91f, 0.97f, 0.82f);
            pal.button_hover     = ImVec4(0.82f, 0.87f, 0.95f, 0.92f);
            pal.button_active    = ImVec4(acc.x, acc.y, acc.z, 0.85f);
            pal.scrollbar_bg     = ImVec4(0.10f, 0.15f, 0.25f, 0.08f);
            pal.scrollbar_grab   = ImVec4(0.30f, 0.38f, 0.52f, 0.46f);
            pal.scrollbar_active = ImVec4(acc.x, acc.y, acc.z, 0.85f);
            pal.shadow_col       = ImVec4(0.06f, 0.10f, 0.20f, 0.24f);
        }
    } else if (p.style == ThemeStyle::Material3) {
        pal.win_rounding  = 28.0f;
        pal.card_rounding = 20.0f;
        pal.btn_rounding  = 24.0f; // Material You pill buttons!
        pal.border_size   = 1.0f;
        if (p.dark_mode) {
            pal.win_bg           = ImVec4(0.082f + acc.x * 0.03f, 0.086f + acc.y * 0.03f, 0.110f + acc.z * 0.04f, 0.96f);
            pal.card_bg          = ImVec4(0.135f + acc.x * 0.04f, 0.142f + acc.y * 0.04f, 0.175f + acc.z * 0.05f, 0.96f);
            pal.code_bg          = ImVec4(0.065f, 0.072f, 0.095f, 0.98f);
            pal.math_bg          = ImVec4(0.14f + acc.x * 0.10f, 0.15f + acc.y * 0.10f, 0.20f + acc.z * 0.10f, 0.92f);
            pal.border           = ImVec4(0.36f + acc.x * 0.12f, 0.39f + acc.y * 0.12f, 0.48f + acc.z * 0.12f, 0.46f);
            pal.specular_top     = ImVec4(1.0f, 1.0f, 1.0f, 0.04f);
            pal.text             = ImVec4(0.92f, 0.93f, 0.97f, 1.00f);
            pal.text_muted       = ImVec4(0.68f, 0.71f, 0.79f, 1.00f);
            pal.accent_soft      = ImVec4(acc.x, acc.y, acc.z, 0.28f);
            pal.button           = ImVec4(0.18f + acc.x * 0.07f, 0.19f + acc.y * 0.07f, 0.24f + acc.z * 0.08f, 1.00f);
            pal.button_hover     = Shift(pal.button, 0.06f, 1.00f);
            pal.button_active    = acc;
            pal.scrollbar_bg     = ImVec4(1.0f, 1.0f, 1.0f, 0.06f);
            pal.scrollbar_grab   = ImVec4(acc.x * 0.5f + 0.35f, acc.y * 0.5f + 0.35f, acc.z * 0.5f + 0.40f, 0.58f);
            pal.scrollbar_active = acc;
            pal.shadow_col       = ImVec4(0.0f, 0.0f, 0.0f, 0.44f);
        } else {
            pal.win_bg           = ImVec4(0.965f - (1.0f - acc.x) * 0.015f, 0.970f - (1.0f - acc.y) * 0.015f, 0.992f, 0.97f);
            pal.card_bg          = ImVec4(0.915f + acc.x * 0.025f, 0.925f + acc.y * 0.025f, 0.960f + acc.z * 0.025f, 0.98f);
            pal.code_bg          = ImVec4(0.895f, 0.912f, 0.948f, 1.00f);
            pal.math_bg          = ImVec4(0.89f + acc.x * 0.07f, 0.91f + acc.y * 0.07f, 0.96f + acc.z * 0.03f, 0.95f);
            pal.border           = ImVec4(0.62f, 0.66f, 0.76f, 0.48f);
            pal.specular_top     = ImVec4(1.0f, 1.0f, 1.0f, 0.15f);
            pal.text             = ImVec4(0.10f, 0.11f, 0.15f, 1.00f);
            pal.text_muted       = ImVec4(0.36f, 0.40f, 0.49f, 1.00f);
            pal.accent_soft      = ImVec4(acc.x, acc.y, acc.z, 0.18f);
            pal.button           = ImVec4(0.86f + acc.x * 0.05f, 0.88f + acc.y * 0.05f, 0.94f + acc.z * 0.04f, 1.00f);
            pal.button_hover     = Shift(pal.button, -0.05f, 1.00f);
            pal.button_active    = acc;
            pal.scrollbar_bg     = ImVec4(0.0f, 0.0f, 0.0f, 0.06f);
            pal.scrollbar_grab   = ImVec4(acc.x * 0.4f + 0.30f, acc.y * 0.4f + 0.34f, acc.z * 0.4f + 0.42f, 0.55f);
            pal.scrollbar_active = acc;
            pal.shadow_col       = ImVec4(0.08f, 0.10f, 0.18f, 0.22f);
        }
    } else { // MIUI / HyperOS
        pal.win_rounding  = 20.0f;
        pal.card_rounding = 14.0f;
        pal.btn_rounding  = 12.0f;
        pal.border_size   = 1.0f;
        if (p.dark_mode) {
            pal.win_bg           = ImVec4(0.102f, 0.106f, 0.125f, 0.94f);
            pal.card_bg          = ImVec4(0.155f, 0.162f, 0.192f, 0.96f);
            pal.code_bg          = ImVec4(0.070f, 0.075f, 0.090f, 0.98f);
            pal.math_bg          = ImVec4(0.145f, 0.165f, 0.210f, 0.92f);
            pal.border           = ImVec4(0.32f, 0.35f, 0.42f, 0.42f);
            pal.specular_top     = ImVec4(1.0f, 1.0f, 1.0f, 0.09f);
            pal.text             = ImVec4(0.95f, 0.96f, 0.98f, 1.00f);
            pal.text_muted       = ImVec4(0.62f, 0.65f, 0.72f, 1.00f);
            pal.accent_soft      = ImVec4(acc.x, acc.y, acc.z, 0.24f);
            pal.button           = ImVec4(0.185f, 0.195f, 0.235f, 1.00f);
            pal.button_hover     = ImVec4(0.245f, 0.260f, 0.310f, 1.00f);
            pal.button_active    = acc;
            pal.scrollbar_bg     = ImVec4(1.0f, 1.0f, 1.0f, 0.06f);
            pal.scrollbar_grab   = ImVec4(0.65f, 0.70f, 0.80f, 0.48f);
            pal.scrollbar_active = acc;
            pal.shadow_col       = ImVec4(0.0f, 0.0f, 0.0f, 0.38f);
        } else {
            pal.win_bg           = ImVec4(0.988f, 0.990f, 0.996f, 0.96f);
            pal.card_bg          = ImVec4(0.945f, 0.952f, 0.968f, 1.00f);
            pal.code_bg          = ImVec4(0.915f, 0.925f, 0.948f, 1.00f);
            pal.math_bg          = ImVec4(0.925f, 0.945f, 0.985f, 1.00f);
            pal.border           = ImVec4(0.76f, 0.79f, 0.86f, 0.65f);
            pal.specular_top     = ImVec4(1.0f, 1.0f, 1.0f, 0.35f);
            pal.text             = ImVec4(0.08f, 0.09f, 0.12f, 1.00f);
            pal.text_muted       = ImVec4(0.42f, 0.45f, 0.53f, 1.00f);
            pal.accent_soft      = ImVec4(acc.x, acc.y, acc.z, 0.16f);
            pal.button           = ImVec4(0.925f, 0.935f, 0.960f, 1.00f);
            pal.button_hover     = ImVec4(0.875f, 0.892f, 0.930f, 1.00f);
            pal.button_active    = acc;
            pal.scrollbar_bg     = ImVec4(0.0f, 0.0f, 0.0f, 0.05f);
            pal.scrollbar_grab   = ImVec4(0.45f, 0.50f, 0.60f, 0.48f);
            pal.scrollbar_active = acc;
            pal.shadow_col       = ImVec4(0.05f, 0.08f, 0.16f, 0.18f);
        }
    }
    return pal;
}

void ThemeEngine::SetTarget(const ThemePrefs& prefs) {
    target_prefs_ = prefs;
    dst_ = ComputePalette(prefs);
    if (!initialized_) {
        cur_ = dst_;
        initialized_ = true;
    }
}

void ThemeEngine::UpdateAndApply(float dt, float ui_scale) {
    if (!initialized_) {
        SetTarget(target_prefs_);
    }
    float t = std::min(1.0f, dt * 10.0f);
    cur_.win_bg           = LerpV4(cur_.win_bg, dst_.win_bg, t);
    cur_.card_bg          = LerpV4(cur_.card_bg, dst_.card_bg, t);
    cur_.code_bg          = LerpV4(cur_.code_bg, dst_.code_bg, t);
    cur_.math_bg          = LerpV4(cur_.math_bg, dst_.math_bg, t);
    cur_.border           = LerpV4(cur_.border, dst_.border, t);
    cur_.specular_top     = LerpV4(cur_.specular_top, dst_.specular_top, t);
    cur_.text             = LerpV4(cur_.text, dst_.text, t);
    cur_.text_muted       = LerpV4(cur_.text_muted, dst_.text_muted, t);
    cur_.accent           = LerpV4(cur_.accent, dst_.accent, t);
    cur_.accent_soft      = LerpV4(cur_.accent_soft, dst_.accent_soft, t);
    cur_.button           = LerpV4(cur_.button, dst_.button, t);
    cur_.button_hover     = LerpV4(cur_.button_hover, dst_.button_hover, t);
    cur_.button_active    = LerpV4(cur_.button_active, dst_.button_active, t);
    cur_.scrollbar_bg     = LerpV4(cur_.scrollbar_bg, dst_.scrollbar_bg, t);
    cur_.scrollbar_grab   = LerpV4(cur_.scrollbar_grab, dst_.scrollbar_grab, t);
    cur_.scrollbar_active = LerpV4(cur_.scrollbar_active, dst_.scrollbar_active, t);
    cur_.shadow_col       = LerpV4(cur_.shadow_col, dst_.shadow_col, t);

    cur_.win_rounding  = LerpF(cur_.win_rounding, dst_.win_rounding, t);
    cur_.card_rounding = LerpF(cur_.card_rounding, dst_.card_rounding, t);
    cur_.btn_rounding  = LerpF(cur_.btn_rounding, dst_.btn_rounding, t);
    cur_.border_size   = LerpF(cur_.border_size, dst_.border_size, t);

    ImGuiStyle& s = ImGui::GetStyle();
    s.WindowRounding    = cur_.win_rounding * ui_scale;
    s.ChildRounding     = cur_.card_rounding * ui_scale;
    s.FrameRounding     = cur_.btn_rounding * ui_scale;
    s.PopupRounding     = cur_.card_rounding * ui_scale;
    // Extra-thick finger-friendly scrollbar!
    s.ScrollbarSize     = 24.0f * ui_scale;
    s.ScrollbarRounding = 12.0f * ui_scale;
    s.GrabRounding      = 10.0f * ui_scale;
    s.GrabMinSize       = 18.0f * ui_scale;
    s.WindowPadding     = ImVec2(16.0f * ui_scale, 14.0f * ui_scale);
    s.FramePadding      = ImVec2(12.0f * ui_scale, 10.0f * ui_scale);
    s.ItemSpacing       = ImVec2(10.0f * ui_scale, 10.0f * ui_scale);
    s.WindowBorderSize  = cur_.border_size;
    s.ChildBorderSize   = 1.0f;

    ImVec4* c = s.Colors;
    c[ImGuiCol_Text]                 = cur_.text;
    c[ImGuiCol_TextDisabled]         = cur_.text_muted;
    c[ImGuiCol_WindowBg]             = cur_.win_bg;
    c[ImGuiCol_ChildBg]              = cur_.card_bg;
    c[ImGuiCol_PopupBg]              = ImVec4(cur_.win_bg.x, cur_.win_bg.y, cur_.win_bg.z, std::min(0.98f, cur_.win_bg.w + 0.14f));
    c[ImGuiCol_Border]               = cur_.border;
    c[ImGuiCol_BorderShadow]         = ImVec4(0, 0, 0, 0);
    c[ImGuiCol_FrameBg]              = cur_.card_bg;
    c[ImGuiCol_FrameBgHovered]       = cur_.button_hover;
    c[ImGuiCol_FrameBgActive]        = cur_.accent_soft;
    c[ImGuiCol_Button]               = cur_.button;
    c[ImGuiCol_ButtonHovered]        = cur_.button_hover;
    c[ImGuiCol_ButtonActive]         = cur_.button_active;
    c[ImGuiCol_Header]               = cur_.accent_soft;
    c[ImGuiCol_HeaderHovered]        = ImVec4(cur_.accent.x, cur_.accent.y, cur_.accent.z, 0.42f);
    c[ImGuiCol_HeaderActive]         = ImVec4(cur_.accent.x, cur_.accent.y, cur_.accent.z, 0.65f);
    c[ImGuiCol_Separator]            = ImVec4(cur_.border.x, cur_.border.y, cur_.border.z, cur_.border.w * 0.65f);
    c[ImGuiCol_ScrollbarBg]          = cur_.scrollbar_bg;
    c[ImGuiCol_ScrollbarGrab]        = cur_.scrollbar_grab;
    c[ImGuiCol_ScrollbarGrabHovered] = cur_.scrollbar_active;
    c[ImGuiCol_ScrollbarGrabActive]  = cur_.scrollbar_active;
    c[ImGuiCol_SliderGrab]           = cur_.accent;
    c[ImGuiCol_SliderGrabActive]     = Shift(cur_.accent, 0.10f, 1.0f);
    c[ImGuiCol_CheckMark]            = cur_.accent;
}

void ThemeEngine::DrawWindowChrome(ImDrawList* dl, ImVec2 pmin, ImVec2 pmax, float ui_scale, float alpha) const {
    if (!dl || alpha <= 0.01f) return;
    float r = cur_.win_rounding * ui_scale;

    // 1. Soft multi-layer ambient shadow
    for (int i = 3; i >= 1; --i) {
        float spread = (float)i * 4.0f * ui_scale;
        float yOff = (float)i * 2.5f * ui_scale;
        float a = (0.36f / (float)i) * alpha;
        dl->AddRectFilled(
            ImVec2(pmin.x - spread * 0.5f, pmin.y + yOff - spread * 0.25f),
            ImVec2(pmax.x + spread * 0.5f, pmax.y + yOff + spread * 0.5f),
            ToCol32(cur_.shadow_col, a),
            r + spread * 0.4f
        );
    }

    // 2. Apple Liquid Glass top refraction sheen & luminous specular rim
    if (target_prefs_.style == ThemeStyle::AppleGlass) {
        float sheenH = std::min((pmax.y - pmin.y) * 0.26f, 74.0f * ui_scale);
        ImU32 topCol = ToCol32(cur_.specular_top, alpha);
        ImU32 botCol = ToCol32(cur_.specular_top, 0.0f);
        dl->AddRectFilledMultiColor(
            ImVec2(pmin.x + r * 0.35f, pmin.y + 1.5f),
            ImVec2(pmax.x - r * 0.35f, pmin.y + sheenH),
            topCol, topCol, botCol, botCol
        );
        // Luminous inner glass rim
        dl->AddRect(
            ImVec2(pmin.x + 1.0f, pmin.y + 1.0f),
            ImVec2(pmax.x - 1.0f, pmax.y - 1.0f),
            ToCol32(ImVec4(1.0f, 1.0f, 1.0f, target_prefs_.dark_mode ? 0.24f : 0.78f), alpha),
            r, 0, 1.4f * ui_scale * 0.5f
        );
    } else if (target_prefs_.style == ThemeStyle::MIUI) {
        // HyperOS crisp top highlight line
        dl->AddLine(
            ImVec2(pmin.x + r, pmin.y + 1.5f),
            ImVec2(pmax.x - r, pmin.y + 1.5f),
            ToCol32(cur_.specular_top, alpha),
            1.5f
        );
    } else if (target_prefs_.style == ThemeStyle::Material3) {
        // Material You subtle tonal outer ring
        dl->AddRect(
            pmin, pmax,
            ToCol32(cur_.accent, (target_prefs_.dark_mode ? 0.22f : 0.16f) * alpha),
            r, 0, 1.5f
        );
    }
}

ThemePrefs ThemeEngine::LoadPrefs(const char* path) {
    ThemePrefs prefs;
    std::ifstream in(path);
    if (!in) return prefs;
    try {
        nlohmann::json j = nlohmann::json::parse(in);
        prefs.floating_ball_mode = j.value("floating_ball_mode", true);
        prefs.dark_mode          = j.value("dark_mode", true);
        int st = j.value("theme_style", 0);
        if (st >= 0 && st <= 2) prefs.style = static_cast<ThemeStyle>(st);
        prefs.accent_r        = std::clamp(j.value("accent_r", 0.23f), 0.05f, 1.0f);
        prefs.accent_g        = std::clamp(j.value("accent_g", 0.51f), 0.05f, 1.0f);
        prefs.accent_b        = std::clamp(j.value("accent_b", 0.98f), 0.05f, 1.0f);
        prefs.result_win_w    = j.value("result_win_w", 0.0f);
        prefs.result_win_h    = j.value("result_win_h", 0.0f);
        prefs.target_lang_idx = std::clamp(j.value("target_lang_idx", 0), 0, 7);
    } catch (...) {
    }
    return prefs;
}

void ThemeEngine::SavePrefs(const ThemePrefs& prefs, const char* path) {
    std::ofstream out(path, std::ios::trunc);
    if (!out) return;
    nlohmann::json j = {
        {"floating_ball_mode", prefs.floating_ball_mode},
        {"dark_mode", prefs.dark_mode},
        {"theme_style", static_cast<int>(prefs.style)},
        {"accent_r", prefs.accent_r},
        {"accent_g", prefs.accent_g},
        {"accent_b", prefs.accent_b},
        {"result_win_w", prefs.result_win_w},
        {"result_win_h", prefs.result_win_h},
        {"target_lang_idx", prefs.target_lang_idx}
    };
    out << j.dump(2) << "\n";
}
