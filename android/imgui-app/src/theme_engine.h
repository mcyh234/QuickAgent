#pragma once

#include "imgui.h"
#include <string>

enum class ThemeStyle {
    AppleGlass = 0, // Apple Liquid Glass (translucent frosted glass + specular rim + spring feel)
    Material3  = 1, // Android Material You / Material 3 (tonal surfaces + pill buttons)
    MIUI       = 2  // Xiaomi MIUI / HyperOS (crisp squircle cards + clean contrast)
};

struct ThemePrefs {
    ThemeStyle style = ThemeStyle::AppleGlass;
    bool dark_mode = true;
    float accent_r = 0.23f;
    float accent_g = 0.51f;
    float accent_b = 0.98f;
    bool floating_ball_mode = true;
    float result_win_w = 0.0f;
    float result_win_h = 0.0f;
    int target_lang_idx = 0; // 0=自动, 1=英语, 2=日语, 3=韩语, 4=法语, 5=德语, 6=西班牙语, 7=俄语
};

struct ThemePalette {
    ImVec4 win_bg;
    ImVec4 card_bg;
    ImVec4 code_bg;
    ImVec4 math_bg;
    ImVec4 border;
    ImVec4 specular_top;
    ImVec4 text;
    ImVec4 text_muted;
    ImVec4 accent;
    ImVec4 accent_soft;
    ImVec4 button;
    ImVec4 button_hover;
    ImVec4 button_active;
    ImVec4 scrollbar_bg;
    ImVec4 scrollbar_grab;
    ImVec4 scrollbar_active;
    ImVec4 shadow_col;

    float win_rounding = 22.0f;
    float card_rounding = 16.0f;
    float btn_rounding = 14.0f;
    float border_size = 1.2f;
};

class ThemeEngine {
public:
    void SetTarget(const ThemePrefs& prefs);
    // Smoothly animates color & geometry transitions every frame and applies to ImGuiStyle
    void UpdateAndApply(float dt, float ui_scale);

    const ThemePalette& Current() const { return cur_; }
    ThemeStyle Style() const { return target_prefs_.style; }
    bool IsDark() const { return target_prefs_.dark_mode; }

    // Draws authentic Liquid Glass / Material 3 / HyperOS card chrome (shadow + refraction sheen + rim)
    void DrawWindowChrome(ImDrawList* dl, ImVec2 pmin, ImVec2 pmax, float ui_scale, float alpha = 1.0f) const;

    static ThemePrefs LoadPrefs(const char* path = "/sdcard/QuickAgent/ui_prefs.json");
    static void SavePrefs(const ThemePrefs& prefs, const char* path = "/sdcard/QuickAgent/ui_prefs.json");

private:
    static ThemePalette ComputePalette(const ThemePrefs& p);

    ThemePrefs target_prefs_;
    ThemePalette cur_;
    ThemePalette dst_;
    bool initialized_ = false;
};
