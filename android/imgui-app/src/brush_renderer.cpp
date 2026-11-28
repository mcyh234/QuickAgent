#include "brush_renderer.h"

#include <algorithm>
#include <cmath>
#include <cstdio>

namespace {

const char* kBrushVertSrc3 = R"(#version 300 es
precision highp float;
layout(location = 0) in vec2 aPos;
void main() {
    gl_Position = vec4(aPos, 0.0, 1.0);
}
)";

const char* kBrushFragSrc3 = R"(#version 300 es
precision mediump float;
uniform vec4 uColor;
out vec4 FragColor;
void main() {
    FragColor = uColor;
}
)";

const char* kBrushVertSrc2 = R"(#version 100
precision highp float;
attribute vec2 aPos;
void main() {
    gl_Position = vec4(aPos, 0.0, 1.0);
}
)";

const char* kBrushFragSrc2 = R"(#version 100
precision mediump float;
uniform vec4 uColor;
void main() {
    gl_FragColor = uColor;
}
)";

GLuint CompileShader(GLenum type, const char* src) {
    GLuint sh = glCreateShader(type);
    glShaderSource(sh, 1, &src, nullptr);
    glCompileShader(sh);
    GLint ok = 0;
    glGetShaderiv(sh, GL_COMPILE_STATUS, &ok);
    if (!ok) {
        char log[512]{};
        glGetShaderInfoLog(sh, sizeof(log), nullptr, log);
        fprintf(stderr, "[brush] shader error: %s\n", log);
        glDeleteShader(sh);
        return 0;
    }
    return sh;
}

} // namespace

BrushFBORenderer::~BrushFBORenderer() {
    Destroy();
}

bool BrushFBORenderer::InitShader() {
    const char* vsrc = (gl_major_ >= 3) ? kBrushVertSrc3 : kBrushVertSrc2;
    const char* fsrc = (gl_major_ >= 3) ? kBrushFragSrc3 : kBrushFragSrc2;
    GLuint vs = CompileShader(GL_VERTEX_SHADER, vsrc);
    GLuint fs = CompileShader(GL_FRAGMENT_SHADER, fsrc);
    if (!vs || !fs) {
        if (vs) glDeleteShader(vs);
        if (fs) glDeleteShader(fs);
        return false;
    }
    prog_ = glCreateProgram();
    glAttachShader(prog_, vs);
    glAttachShader(prog_, fs);
    glBindAttribLocation(prog_, 0, "aPos");
    glLinkProgram(prog_);
    glDeleteShader(vs);
    glDeleteShader(fs);
    GLint ok = 0;
    glGetProgramiv(prog_, GL_LINK_STATUS, &ok);
    if (!ok) {
        glDeleteProgram(prog_);
        prog_ = 0;
        return false;
    }
    loc_color_ = glGetUniformLocation(prog_, "uColor");
    loc_pos_ = glGetAttribLocation(prog_, "aPos");
    if (loc_pos_ < 0) loc_pos_ = 0;
    glGenBuffers(1, &vbo_);
    return true;
}

void BrushFBORenderer::RebuildFBO(int w, int h) {
    if (w <= 0 || h <= 0) return;
    if (tex_) { glDeleteTextures(1, &tex_); tex_ = 0; }
    if (fbo_) { glDeleteFramebuffers(1, &fbo_); fbo_ = 0; }

    width_ = w;
    height_ = h;
    glGenTextures(1, &tex_);
    glBindTexture(GL_TEXTURE_2D, tex_);
    GLint internalFmt = (gl_major_ >= 3) ? GL_RGBA8 : GL_RGBA;
    glTexImage2D(GL_TEXTURE_2D, 0, internalFmt, w, h, 0, GL_RGBA, GL_UNSIGNED_BYTE, nullptr);
    glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_MIN_FILTER, GL_LINEAR);
    glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_MAG_FILTER, GL_LINEAR);
    glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_WRAP_S, GL_CLAMP_TO_EDGE);
    glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_WRAP_T, GL_CLAMP_TO_EDGE);

    glGenFramebuffers(1, &fbo_);
    glBindFramebuffer(GL_FRAMEBUFFER, fbo_);
    glFramebufferTexture2D(GL_FRAMEBUFFER, GL_COLOR_ATTACHMENT0, GL_TEXTURE_2D, tex_, 0);
    glViewport(0, 0, w, h);
    glClearColor(0.0f, 0.0f, 0.0f, 0.0f);
    glClear(GL_COLOR_BUFFER_BIT);
    glBindFramebuffer(GL_FRAMEBUFFER, 0);
    glBindTexture(GL_TEXTURE_2D, 0);

    std::lock_guard<std::mutex> lk(mu_);
    dirty_ = true;
}

bool BrushFBORenderer::Init(int width, int height, int gl_major) {
    gl_major_ = gl_major;
    if (!InitShader()) return false;
    RebuildFBO(width, height);
    return fbo_ != 0 && tex_ != 0;
}

void BrushFBORenderer::Resize(int width, int height) {
    if (width == width_ && height == height_) return;
    RebuildFBO(width, height);
}

void BrushFBORenderer::Destroy() {
    if (vbo_) { glDeleteBuffers(1, &vbo_); vbo_ = 0; }
    if (prog_) { glDeleteProgram(prog_); prog_ = 0; }
    if (tex_) { glDeleteTextures(1, &tex_); tex_ = 0; }
    if (fbo_) { glDeleteFramebuffers(1, &fbo_); fbo_ = 0; }
}

void BrushFBORenderer::StartStroke(const std::string& id, float r, float g, float b, float norm_w, bool eraser, const std::vector<BrushPt>& pts) {
    std::lock_guard<std::mutex> lk(mu_);
    BrushStrokeData s;
    s.id = id;
    s.r = r; s.g = g; s.b = b; s.a = 1.0f;
    s.norm_width = std::max(0.002f, std::min(0.15f, norm_w));
    s.eraser = eraser;
    s.points = pts;
    strokes_.push_back(std::move(s));
    has_strokes_ = !strokes_.empty();
    dirty_ = true;
}

void BrushFBORenderer::AppendPoints(const std::string& id, const std::vector<BrushPt>& pts) {
    if (pts.empty()) return;
    std::lock_guard<std::mutex> lk(mu_);
    for (int i = (int)strokes_.size() - 1; i >= 0; --i) {
        if (id.empty() || strokes_[i].id == id) {
            strokes_[i].points.insert(strokes_[i].points.end(), pts.begin(), pts.end());
            dirty_ = true;
            return;
        }
    }
}

void BrushFBORenderer::Undo() {
    std::lock_guard<std::mutex> lk(mu_);
    if (!strokes_.empty()) {
        strokes_.pop_back();
        has_strokes_ = !strokes_.empty();
        dirty_ = true;
    }
}

void BrushFBORenderer::Clear() {
    std::lock_guard<std::mutex> lk(mu_);
    strokes_.clear();
    has_strokes_ = false;
    dirty_ = true;
}

void BrushFBORenderer::ReplaceAll(std::vector<BrushStrokeData> all) {
    std::lock_guard<std::mutex> lk(mu_);
    strokes_ = std::move(all);
    has_strokes_ = !strokes_.empty();
    dirty_ = true;
}

bool BrushFBORenderer::HasStrokes() const {
    std::lock_guard<std::mutex> lk(mu_);
    return has_strokes_;
}

void BrushFBORenderer::DrawStrokeGeometry(const BrushStrokeData& s) {
    if (s.points.empty() || width_ <= 0 || height_ <= 0) return;

    float ref = (float)std::min(width_, height_);
    float radius = std::max(1.5f, s.norm_width * ref * 0.5f);

    // Smooth quadratic Bezier densification
    std::vector<BrushPt> dense;
    dense.reserve(s.points.size() * 3);
    auto toPx = [&](BrushPt p) -> BrushPt { return {p.x * width_, p.y * height_}; };

    if (s.points.size() == 1) {
        dense.push_back(toPx(s.points[0]));
    } else {
        dense.push_back(toPx(s.points[0]));
        for (size_t i = 1; i < s.points.size(); ++i) {
            BrushPt p0 = toPx(s.points[i - 1]);
            BrushPt p1 = toPx(s.points[i]);
            float dist = std::hypot(p1.x - p0.x, p1.y - p0.y);
            int steps = std::max(1, std::min(16, (int)(dist / std::max(2.0f, radius * 0.45f))));
            for (int k = 1; k <= steps; ++k) {
                float t = (float)k / (float)steps;
                dense.push_back({p0.x + (p1.x - p0.x) * t, p0.y + (p1.y - p0.y) * t});
            }
        }
    }

    // Build triangle list in NDC (y flipped so 0=top matches screen coordinates)
    std::vector<float> verts;
    verts.reserve(dense.size() * 24);
    auto pushNDC = [&](float px, float py) {
        float nx = (px / (float)width_) * 2.0f - 1.0f;
        float ny = 1.0f - (py / (float)height_) * 2.0f;
        verts.push_back(nx);
        verts.push_back(ny);
    };

    auto pushDisc = [&](float cx, float cy) {
        constexpr int kSegs = 12;
        for (int k = 0; k < kSegs; ++k) {
            float a0 = (float)k * (6.2831853f / kSegs);
            float a1 = (float)(k + 1) * (6.2831853f / kSegs);
            pushNDC(cx, cy);
            pushNDC(cx + std::cos(a0) * radius, cy + std::sin(a0) * radius);
            pushNDC(cx + std::cos(a1) * radius, cy + std::sin(a1) * radius);
        }
    };

    if (dense.size() == 1) {
        pushDisc(dense[0].x, dense[0].y);
    } else {
        pushDisc(dense[0].x, dense[0].y);
        for (size_t i = 1; i < dense.size(); ++i) {
            float x0 = dense[i - 1].x, y0 = dense[i - 1].y;
            float x1 = dense[i].x, y1 = dense[i].y;
            float dx = x1 - x0, dy = y1 - y0;
            float len = std::hypot(dx, dy);
            if (len < 0.01f) continue;
            float nx = -dy / len * radius;
            float ny = dx / len * radius;

            pushNDC(x0 + nx, y0 + ny);
            pushNDC(x0 - nx, y0 - ny);
            pushNDC(x1 + nx, y1 + ny);

            pushNDC(x1 + nx, y1 + ny);
            pushNDC(x0 - nx, y0 - ny);
            pushNDC(x1 - nx, y1 - ny);

            pushDisc(x1, y1);
        }
    }

    if (verts.empty()) return;

    glBindBuffer(GL_ARRAY_BUFFER, vbo_);
    glBufferData(GL_ARRAY_BUFFER, (GLsizeiptr)(verts.size() * sizeof(float)), verts.data(), GL_STREAM_DRAW);
    glEnableVertexAttribArray((GLuint)loc_pos_);
    glVertexAttribPointer((GLuint)loc_pos_, 2, GL_FLOAT, GL_FALSE, 2 * sizeof(float), (void*)0);

    if (s.eraser) {
        // Erase alpha and RGB back to (0,0,0,0) transparently!
        glBlendFunc(GL_ZERO, GL_ONE_MINUS_SRC_ALPHA);
        glUniform4f(loc_color_, 0.0f, 0.0f, 0.0f, 1.0f);
    } else {
        glBlendFunc(GL_SRC_ALPHA, GL_ONE_MINUS_SRC_ALPHA);
        glUniform4f(loc_color_, s.r, s.g, s.b, s.a);
    }

    glDrawArrays(GL_TRIANGLES, 0, (GLsizei)(verts.size() / 2));
}

void BrushFBORenderer::UpdateTextureIfDirty() {
    std::vector<BrushStrokeData> copy;
    {
        std::lock_guard<std::mutex> lk(mu_);
        if (!dirty_) return;
        dirty_ = false;
        copy = strokes_;
    }
    if (!fbo_ || !prog_) return;

    GLint prevFbo = 0;
    glGetIntegerv(GL_FRAMEBUFFER_BINDING, &prevFbo);
    GLint prevProg = 0;
    glGetIntegerv(GL_CURRENT_PROGRAM, &prevProg);
    GLint prevBuf = 0;
    glGetIntegerv(GL_ARRAY_BUFFER_BINDING, &prevBuf);
    GLint prevViewport[4] = {0, 0, width_, height_};
    glGetIntegerv(GL_VIEWPORT, prevViewport);

    glBindFramebuffer(GL_FRAMEBUFFER, fbo_);
    glViewport(0, 0, width_, height_);
    glDisable(GL_SCISSOR_TEST);
    glDisable(GL_DEPTH_TEST);
    glClearColor(0.0f, 0.0f, 0.0f, 0.0f);
    glClear(GL_COLOR_BUFFER_BIT);

    glEnable(GL_BLEND);
    glBlendEquation(GL_FUNC_ADD);
    glUseProgram(prog_);

    for (const auto& s : copy) {
        DrawStrokeGeometry(s);
    }

    glBindBuffer(GL_ARRAY_BUFFER, (GLuint)prevBuf);
    glUseProgram((GLuint)prevProg);
    glBindFramebuffer(GL_FRAMEBUFFER, (GLuint)prevFbo);
    glViewport(prevViewport[0], prevViewport[1], prevViewport[2], prevViewport[3]);
}
