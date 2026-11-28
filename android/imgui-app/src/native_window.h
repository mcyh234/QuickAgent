#pragma once

#include <android/native_window.h>
#include <EGL/egl.h>
#include <GLES3/gl3.h>
#include <cstdint>

struct DisplayMetricsInfo {
    int32_t width = 1080;
    int32_t height = 2400;
    int32_t phys_width = 1080;
    int32_t phys_height = 2400;
    int32_t orientation = 0; // 0=0deg, 1=90deg, 2=180deg, 3=270deg
};

class NativeOverlayWindow {
public:
    NativeOverlayWindow() = default;
    ~NativeOverlayWindow();

    bool Init(const char* name = "QuickAgentOverlay");
    void Destroy();

    // Checks if screen orientation/size changed; recreates surface if needed.
    bool CheckResize();

    void BeginFrame();
    void EndFrame();

    const DisplayMetricsInfo& Metrics() const { return metrics_; }
    ANativeWindow* Window() const { return native_window_; }
    int GLMajorVersion() const { return gl_major_; }

private:
    bool ResolveLibGuiSymbols();
    bool QueryDisplayMetrics(DisplayMetricsInfo& out);
    bool CreateSurface(int32_t w, int32_t h, const char* name);
    void DestroySurface();
    bool InitEGL();
    void DestroyEGL();

    void* libgui_ = nullptr;
    void* libutils_ = nullptr;

    void* client_ = nullptr;
    void* tx_ = nullptr;
    void* surface_control_ = nullptr;
    void* surface_obj_ = nullptr;
    ANativeWindow* native_window_ = nullptr;

    EGLDisplay egl_display_ = EGL_NO_DISPLAY;
    EGLConfig egl_config_ = nullptr;
    EGLSurface egl_surface_ = EGL_NO_SURFACE;
    EGLContext egl_context_ = EGL_NO_CONTEXT;
    int gl_major_ = 3;

    DisplayMetricsInfo metrics_;
    int android_sdk_ = 33;
    int android_release_ = 13;
    const char* name_ = "QuickAgentOverlay";
};
