#pragma once

#include "theme_engine.h"
#include "imgui.h"
#include <GLES3/gl3.h>
#include <cstdint>
#include <mutex>
#include <string>
#include <unordered_map>
#include <vector>

struct CachedRemoteImage {
    enum class State { Loading, Ready, Failed };
    State state = State::Loading;
    int width = 0;
    int height = 0;
    GLuint tex_id = 0;
    std::vector<uint8_t> pending_rgba; // decoded by worker thread, uploaded on GL thread
    std::string error;
};

class RichImageCache {
public:
    ~RichImageCache();

    // Must be called on GL thread once per frame to upload newly downloaded images
    void PumpUploads();
    void ClearAll();

    // Requests image if unseen; returns current state + GL texture info
    bool GetOrFetch(const std::string& url, GLuint& out_tex, int& out_w, int& out_h, CachedRemoteImage::State& out_state);

private:
    std::mutex mu_;
    std::unordered_map<std::string, CachedRemoteImage> items_;
};

// Converts LaTeX expressions into clean Unicode math for inline rendering
std::string CleanLatexToUnicode(const std::string& tex);

// Renders rich Markdown + inline/display LaTeX + 2D Fractions + 2D Matrices + Tables + Code + HTTP Images!
void RenderRichMarkdown(const std::string& markdown,
                        const ThemePalette& pal,
                        float ui_scale,
                        RichImageCache& img_cache);
