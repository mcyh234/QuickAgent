#pragma once

#include <GLES3/gl3.h>
#include <mutex>
#include <string>
#include <vector>

struct BrushPt {
    float x = 0.0f;
    float y = 0.0f;
};

struct BrushStrokeData {
    std::string id;
    float r = 1.0f, g = 0.25f, b = 0.25f, a = 1.0f;
    float norm_width = 0.008f;
    bool eraser = false;
    std::vector<BrushPt> points;
};

// Hardware-accelerated OpenGL ES 3 FBO renderer for live PC-to-phone strokes & true transparent eraser.
class BrushFBORenderer {
public:
    BrushFBORenderer() = default;
    ~BrushFBORenderer();

    bool Init(int width, int height, int gl_major = 3);
    void Resize(int width, int height);
    void Destroy();

    // Thread-safe mutations called from IPC thread or ImGui UI
    void StartStroke(const std::string& id, float r, float g, float b, float norm_w, bool eraser, const std::vector<BrushPt>& pts);
    void AppendPoints(const std::string& id, const std::vector<BrushPt>& pts);
    void Undo();
    void Clear();
    void ReplaceAll(std::vector<BrushStrokeData> all);
    bool HasStrokes() const;

    // Must be called on the GL thread before ImGui::Render()
    void UpdateTextureIfDirty();
    GLuint TextureID() const { return tex_; }

private:
    bool InitShader();
    void RebuildFBO(int w, int h);
    void DrawStrokeGeometry(const BrushStrokeData& s);

    mutable std::mutex mu_;
    std::vector<BrushStrokeData> strokes_;
    bool dirty_ = false;
    bool has_strokes_ = false;

    int width_ = 0;
    int height_ = 0;
    int gl_major_ = 3;
    GLuint fbo_ = 0;
    GLuint tex_ = 0;
    GLuint prog_ = 0;
    GLuint vbo_ = 0;
    GLint loc_color_ = -1;
    GLint loc_pos_ = 0;
};
