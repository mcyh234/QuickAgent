#include "native_window.h"

#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <dlfcn.h>
#include <sys/system_properties.h>
#include <string>

namespace {

// Non-trivially-copyable strong pointer matching Android libutils sp<T> ARM64 C++ ABI:
// - Because it defines a user-declared copy constructor & destructor, ARM64 Itanium C++ ABI
//   ALWAYS returns it via indirect result register x8 (just like android::sp<T> in libgui.so!).
// - Its first 8 bytes hold `T* pointer`, matching `const sp<T>&` layout when passed by pointer.
template <typename T>
struct StrongPointer {
    union {
        T* pointer;
        uint8_t padding[32];
    };
    StrongPointer() : pointer(nullptr) {
        std::memset(padding, 0, sizeof(padding));
    }
    StrongPointer(const StrongPointer& o) {
        std::memcpy(padding, o.padding, sizeof(padding));
    }
    StrongPointer& operator=(const StrongPointer& o) {
        if (this != &o) {
            std::memcpy(padding, o.padding, sizeof(padding));
        }
        return *this;
    }
    ~StrongPointer() {}
};

// Generous zeroed opaque buffers (1024 bytes) to survive OEM ROM struct additions on Android 9..16.
struct RawString8 {
    alignas(16) uint8_t storage[1024]{};
};

struct RawLayerMetadata {
    alignas(16) uint8_t storage[1024]{};
};

bool RunShellIntPair(const char* cmd, int32_t& a, int32_t& b) {
    FILE* fp = popen(cmd, "r");
    if (!fp) return false;
    char buf[256]{};
    bool ok = false;
    while (fgets(buf, sizeof(buf), fp)) {
        int x = 0, y = 0;
        if (sscanf(buf, "%dx%d", &x, &y) == 2 && x > 100 && y > 100) {
            a = x;
            b = y;
            ok = true;
        }
    }
    pclose(fp);
    return ok;
}

int QueryOrientationFromDumpsys() {
    FILE* fp = popen("dumpsys display 2>/dev/null | grep -m1 'mCurrentOrientation'", "r");
    if (!fp) return 0;
    char buf[256]{};
    int ori = 0;
    if (fgets(buf, sizeof(buf), fp)) {
        const char* eq = strchr(buf, '=');
        if (eq) ori = atoi(eq + 1);
    }
    pclose(fp);
    if (ori < 0 || ori > 3) ori = 0;
    return ori;
}

int GetAndroidSDK() {
    char prop[PROP_VALUE_MAX]{};
    if (__system_property_get("ro.build.version.sdk", prop) > 0) {
        int v = atoi(prop);
        if (v > 0) return v;
    }
    return 33;
}

int GetAndroidReleaseMajor() {
    char prop[PROP_VALUE_MAX]{};
    if (__system_property_get("ro.build.version.release", prop) > 0) {
        int v = atoi(prop);
        if (v > 0) return v;
    }
    int sdk = GetAndroidSDK();
    if (sdk >= 35) return 15;
    if (sdk >= 34) return 14;
    if (sdk >= 33) return 13;
    if (sdk >= 31) return 12;
    if (sdk >= 30) return 11;
    if (sdk >= 29) return 10;
    return 9;
}

// Function pointers dynamically resolved from /system/lib64/libgui.so & libutils.so.
// IMPORTANT ARM64 ABI NOTES (verified against AOSP libgui.so & working ARM64 binaries):
// 1. Return type `StrongPointer<void>` forces Clang to pass `&result` in register `x8`.
// 2. Passing non-trivial `LayerMetadata` by value in ARM64 Itanium C++ ABI passes a pointer
//    to the caller-allocated `LayerMetadata` in register `x7`, so declaring parameter 8 as
//    `const void* meta_ptr` produces the exact register assignment (`x7 = &meta`) with zero
//    accidental shallow copies of AOSP's internal `std::unordered_map`.
// 3. `android::Surface` places its `ANativeWindow` subobject at byte offset `+0x10` on ARM64.
using FnString8Ctor = void (*)(void*, const char*);
using FnString8Dtor = void (*)(void*);
using FnRefIncStrong = void (*)(const void*, const void*);
using FnRefDecStrong = void (*)(const void*, const void*);
using FnClientCtor = void (*)(void*);
using FnLayerMetaCtor = void (*)(void*);
using FnTxCtor = void (*)(void*);
using FnTxSetLayer = void* (*)(void*, const StrongPointer<void>*, int32_t);
using FnTxSetTrustedOverlay = void* (*)(void*, const StrongPointer<void>*, bool);
using FnTxApply1 = int32_t (*)(void*, bool);
using FnTxApply2 = int32_t (*)(void*, bool, bool);
using FnSCValidate = int32_t (*)(const void*);
using FnSCDisconnect = void (*)(void*);
using FnSCGetSurface = StrongPointer<void> (*)(const void*);

// Android 12..16: parent is `const sp<IBinder>&`, meta is non-trivial by value (`x7 = &meta`), outTransform on `[sp]`
using FnCreateSurfaceIBinder = StrongPointer<void> (*)(
    void* client,
    const void* name_str8,
    uint32_t w,
    uint32_t h,
    int32_t fmt,
    uint32_t flags,
    const StrongPointer<void>* parent_handle,
    const void* meta_ptr,
    uint32_t* out_transform
);

// Android 10..11: parent is `SurfaceControl*` (nullptr), meta is non-trivial by value (`x7 = &meta`)
using FnCreateSurfaceParentPtr = StrongPointer<void> (*)(
    void* client,
    const void* name_str8,
    uint32_t w,
    uint32_t h,
    int32_t fmt,
    uint32_t flags,
    void* parent_sc,
    const void* meta_ptr,
    uint32_t* out_transform
);

// Android 10 (early): no outTransform parameter
using FnCreateSurfaceNoOut = StrongPointer<void> (*)(
    void* client,
    const void* name_str8,
    uint32_t w,
    uint32_t h,
    int32_t fmt,
    uint32_t flags,
    void* parent_sc,
    const void* meta_ptr
);

// Android 9 legacy: int32_t windowType, int32_t ownerUid
using FnCreateSurfaceLegacy9 = StrongPointer<void> (*)(
    void* client,
    const void* name_str8,
    uint32_t w,
    uint32_t h,
    int32_t fmt,
    uint32_t flags,
    void* parent_sc,
    int32_t window_type,
    int32_t owner_uid
);

struct GuiSyms {
    FnString8Ctor str8_ctor = nullptr;
    FnString8Dtor str8_dtor = nullptr;
    FnRefIncStrong inc_strong = nullptr;
    FnRefDecStrong dec_strong = nullptr;
    FnClientCtor client_ctor = nullptr;
    FnLayerMetaCtor meta_ctor = nullptr;
    FnLayerMetaCtor gui_meta_ctor = nullptr;
    FnTxCtor tx_ctor = nullptr;
    FnTxSetLayer tx_set_layer = nullptr;
    FnTxSetTrustedOverlay tx_set_trusted = nullptr;
    FnTxApply1 tx_apply1 = nullptr;
    FnTxApply2 tx_apply2 = nullptr;
    FnSCValidate sc_validate = nullptr;
    FnSCDisconnect sc_disconnect = nullptr;
    FnSCGetSurface sc_get_surface = nullptr;

    FnCreateSurfaceIBinder create_14_gui = nullptr;
    FnCreateSurfaceIBinder create_13_gui = nullptr;
    FnCreateSurfaceIBinder create_12_legacy = nullptr;
    FnCreateSurfaceParentPtr create_10_11 = nullptr;
    FnCreateSurfaceNoOut create_10_noout = nullptr;
    FnCreateSurfaceLegacy9 create_9 = nullptr;
};

GuiSyms g_syms;

template <typename T>
void LoadSym(void* handle, const char* name, T& out) {
    if (!out && handle) {
        out = reinterpret_cast<T>(dlsym(handle, name));
    }
}

void* OpenSystemLib(const char* full_path, const char* short_name) {
    void* h = dlopen(full_path, RTLD_LAZY);
    if (!h) h = dlopen(short_name, RTLD_LAZY);
    return h;
}

} // namespace

NativeOverlayWindow::~NativeOverlayWindow() {
    Destroy();
}

bool NativeOverlayWindow::ResolveLibGuiSymbols() {
    libutils_ = OpenSystemLib("/system/lib64/libutils.so", "libutils.so");
    libgui_ = OpenSystemLib("/system/lib64/libgui.so", "libgui.so");
    if (!libgui_ || !libutils_) {
        fprintf(stderr, "[overlay] dlopen libgui/libutils failed: %s\n", dlerror());
        return false;
    }

    LoadSym(libutils_, "_ZN7android7String8C2EPKc", g_syms.str8_ctor);
    LoadSym(libutils_, "_ZN7android7String8C1EPKc", g_syms.str8_ctor);
    LoadSym(libutils_, "_ZN7android7String8D2Ev", g_syms.str8_dtor);
    LoadSym(libutils_, "_ZN7android7String8D1Ev", g_syms.str8_dtor);
    LoadSym(libutils_, "_ZNK7android7RefBase9incStrongEPKv", g_syms.inc_strong);
    LoadSym(libutils_, "_ZNK7android7RefBase9decStrongEPKv", g_syms.dec_strong);

    LoadSym(libgui_, "_ZN7android21SurfaceComposerClientC2Ev", g_syms.client_ctor);
    LoadSym(libgui_, "_ZN7android21SurfaceComposerClientC1Ev", g_syms.client_ctor);

    LoadSym(libgui_, "_ZN7android13LayerMetadataC2Ev", g_syms.meta_ctor);
    LoadSym(libgui_, "_ZN7android13LayerMetadataC1Ev", g_syms.meta_ctor);
    LoadSym(libgui_, "_ZN7android3gui13LayerMetadataC2Ev", g_syms.gui_meta_ctor);
    LoadSym(libgui_, "_ZN7android3gui13LayerMetadataC1Ev", g_syms.gui_meta_ctor);

    LoadSym(libgui_, "_ZN7android21SurfaceComposerClient11TransactionC2Ev", g_syms.tx_ctor);
    LoadSym(libgui_, "_ZN7android21SurfaceComposerClient11TransactionC1Ev", g_syms.tx_ctor);
    LoadSym(libgui_, "_ZN7android21SurfaceComposerClient11Transaction8setLayerERKNS_2spINS_14SurfaceControlEEEi", g_syms.tx_set_layer);
    LoadSym(libgui_, "_ZN7android21SurfaceComposerClient11Transaction17setTrustedOverlayERKNS_2spINS_14SurfaceControlEEEb", g_syms.tx_set_trusted);
    LoadSym(libgui_, "_ZN7android21SurfaceComposerClient11Transaction5applyEb", g_syms.tx_apply1);
    LoadSym(libgui_, "_ZN7android21SurfaceComposerClient11Transaction5applyEbb", g_syms.tx_apply2);

    LoadSym(libgui_, "_ZNK7android14SurfaceControl8validateEv", g_syms.sc_validate);
    LoadSym(libgui_, "_ZN7android14SurfaceControl10disconnectEv", g_syms.sc_disconnect);
    LoadSym(libgui_, "_ZNK7android14SurfaceControl10getSurfaceEv", g_syms.sc_get_surface);
    LoadSym(libgui_, "_ZN7android14SurfaceControl10getSurfaceEv", g_syms.sc_get_surface);

    // Resolve all Android 9..16 createSurface overloads cleanly by LayerMetadata namespace
    LoadSym(libgui_, "_ZN7android21SurfaceComposerClient13createSurfaceERKNS_7String8EjjiiRKNS_2spINS_7IBinderEEENS_3gui13LayerMetadataEPj", g_syms.create_14_gui);
    LoadSym(libgui_, "_ZN7android21SurfaceComposerClient13createSurfaceERKNS_7String8EjjijRKNS_2spINS_7IBinderEEENS_3gui13LayerMetadataEPj", g_syms.create_13_gui);
    LoadSym(libgui_, "_ZN7android21SurfaceComposerClient13createSurfaceERKNS_7String8EjjijRKNS_2spINS_7IBinderEEENS_13LayerMetadataEPj", g_syms.create_12_legacy);
    LoadSym(libgui_, "_ZN7android21SurfaceComposerClient13createSurfaceERKNS_7String8EjjijPNS_14SurfaceControlENS_13LayerMetadataEPj", g_syms.create_10_11);
    LoadSym(libgui_, "_ZN7android21SurfaceComposerClient13createSurfaceERKNS_7String8EjjijPNS_14SurfaceControlENS_13LayerMetadataE", g_syms.create_10_noout);
    LoadSym(libgui_, "_ZN7android21SurfaceComposerClient13createSurfaceERKNS_7String8EjjijPNS_14SurfaceControlEii", g_syms.create_9);

    fprintf(stderr,
            "[overlay] symbols: sdk=%d release=%d str8=%d client=%d getSurf=%d "
            "c14=%d c13g=%d c12=%d c10=%d c10n=%d c9=%d meta=%d gmeta=%d tx=%d apply1=%d apply2=%d\n",
            android_sdk_, android_release_,
            g_syms.str8_ctor != nullptr,
            g_syms.client_ctor != nullptr,
            g_syms.sc_get_surface != nullptr,
            g_syms.create_14_gui != nullptr,
            g_syms.create_13_gui != nullptr,
            g_syms.create_12_legacy != nullptr,
            g_syms.create_10_11 != nullptr,
            g_syms.create_10_noout != nullptr,
            g_syms.create_9 != nullptr,
            g_syms.meta_ctor != nullptr,
            g_syms.gui_meta_ctor != nullptr,
            g_syms.tx_ctor != nullptr,
            g_syms.tx_apply1 != nullptr,
            g_syms.tx_apply2 != nullptr);

    if (!g_syms.str8_ctor || !g_syms.client_ctor || !g_syms.sc_get_surface) {
        fprintf(stderr, "[overlay] required libgui/libutils symbols missing\n");
        return false;
    }
    if (!g_syms.create_14_gui && !g_syms.create_13_gui && !g_syms.create_12_legacy &&
        !g_syms.create_10_11 && !g_syms.create_10_noout && !g_syms.create_9) {
        fprintf(stderr, "[overlay] no compatible createSurface symbol found on SDK %d\n", android_sdk_);
        return false;
    }
    return true;
}

bool NativeOverlayWindow::QueryDisplayMetrics(DisplayMetricsInfo& out) {
    int32_t pw = 1080, ph = 2400;
    if (!RunShellIntPair("wm size 2>/dev/null | sed -n 's/.*Override size: //p'", pw, ph)) {
        RunShellIntPair("wm size 2>/dev/null | sed -n 's/.*Physical size: //p'", pw, ph);
    }
    int32_t ori = QueryOrientationFromDumpsys();
    out.phys_width = pw;
    out.phys_height = ph;
    out.orientation = ori;
    if (ori == 1 || ori == 3) {
        out.width = ph;
        out.height = pw;
    } else {
        out.width = pw;
        out.height = ph;
    }
    return out.width > 0 && out.height > 0;
}

bool NativeOverlayWindow::CreateSurface(int32_t w, int32_t h, const char* name) {
    if (!client_) {
        client_ = std::calloc(1, 1024);
        if (!client_) return false;
        g_syms.client_ctor(client_);
        if (g_syms.inc_strong) g_syms.inc_strong(client_, client_);
    }

    RawString8 s8;
    g_syms.str8_ctor(&s8, name);

    // PIXEL_FORMAT_RGBA_8888 = 1, flags = 0 (transparent non-opaque buffer surface)
    constexpr int32_t kFormatRGBA8888 = 1;
    constexpr uint32_t kFlags = 0;

    StrongPointer<void> parentHandle;
    StrongPointer<void> sc;

    if (g_syms.create_14_gui) {
        RawLayerMetadata meta;
        if (g_syms.gui_meta_ctor) g_syms.gui_meta_ctor(&meta);
        else if (g_syms.meta_ctor) g_syms.meta_ctor(&meta);
        fprintf(stderr, "[overlay] calling createSurface (Android 14+ gui::LayerMetadata) %dx%d\n", w, h);
        sc = g_syms.create_14_gui(client_, &s8, (uint32_t)w, (uint32_t)h, kFormatRGBA8888, kFlags, &parentHandle, &meta, nullptr);
    } else if (g_syms.create_13_gui) {
        RawLayerMetadata meta;
        if (g_syms.gui_meta_ctor) g_syms.gui_meta_ctor(&meta);
        else if (g_syms.meta_ctor) g_syms.meta_ctor(&meta);
        fprintf(stderr, "[overlay] calling createSurface (Android 13 gui::LayerMetadata) %dx%d\n", w, h);
        sc = g_syms.create_13_gui(client_, &s8, (uint32_t)w, (uint32_t)h, kFormatRGBA8888, kFlags, &parentHandle, &meta, nullptr);
    } else if (g_syms.create_12_legacy) {
        RawLayerMetadata meta;
        if (g_syms.meta_ctor) g_syms.meta_ctor(&meta);
        fprintf(stderr, "[overlay] calling createSurface (Android 12-13 LayerMetadata) %dx%d\n", w, h);
        sc = g_syms.create_12_legacy(client_, &s8, (uint32_t)w, (uint32_t)h, kFormatRGBA8888, kFlags, &parentHandle, &meta, nullptr);
    } else if (g_syms.create_10_11) {
        RawLayerMetadata meta;
        if (g_syms.meta_ctor) g_syms.meta_ctor(&meta);
        fprintf(stderr, "[overlay] calling createSurface (Android 10-11) %dx%d\n", w, h);
        sc = g_syms.create_10_11(client_, &s8, (uint32_t)w, (uint32_t)h, kFormatRGBA8888, kFlags, nullptr, &meta, nullptr);
    } else if (g_syms.create_10_noout) {
        RawLayerMetadata meta;
        if (g_syms.meta_ctor) g_syms.meta_ctor(&meta);
        fprintf(stderr, "[overlay] calling createSurface (Android 10 no-out) %dx%d\n", w, h);
        sc = g_syms.create_10_noout(client_, &s8, (uint32_t)w, (uint32_t)h, kFormatRGBA8888, kFlags, nullptr, &meta);
    } else if (g_syms.create_9) {
        fprintf(stderr, "[overlay] calling createSurface (Android 9) %dx%d\n", w, h);
        sc = g_syms.create_9(client_, &s8, (uint32_t)w, (uint32_t)h, kFormatRGBA8888, kFlags, nullptr, -1, -1);
    }

    if (g_syms.str8_dtor) g_syms.str8_dtor(&s8);

    if (!sc.pointer) {
        fprintf(stderr, "[overlay] SurfaceComposerClient::createSurface returned null\n");
        return false;
    }
    surface_control_ = sc.pointer;

    if (g_syms.sc_validate) {
        // Android SurfaceControl::validate() returns status_t: NO_ERROR (0) means valid!
        int32_t rc = g_syms.sc_validate(surface_control_);
        if (rc != 0) {
            fprintf(stderr, "[overlay] SurfaceControl::validate() failed (status=%d)\n", rc);
            return false;
        }
    }

    // Raise overlay to top layer & mark trusted overlay (Android 12+) using async/oneWay apply
    if (g_syms.tx_ctor) {
        if (!tx_) {
            tx_ = std::calloc(1, 1024);
            if (tx_) g_syms.tx_ctor(tx_);
        }
        if (tx_) {
            if (g_syms.tx_set_layer) {
                g_syms.tx_set_layer(tx_, &sc, 0x7FFFFFFE);
            }
            if (android_release_ >= 12 && g_syms.tx_set_trusted) {
                g_syms.tx_set_trusted(tx_, &sc, true);
            }
            if (android_release_ > 12 && g_syms.tx_apply2) {
                g_syms.tx_apply2(tx_, false, true);
            } else if (g_syms.tx_apply1) {
                g_syms.tx_apply1(tx_, false);
            } else if (g_syms.tx_apply2) {
                g_syms.tx_apply2(tx_, false, true);
            }
        }
    }

    StrongPointer<void> surf = g_syms.sc_get_surface(surface_control_);
    if (!surf.pointer) {
        fprintf(stderr, "[overlay] SurfaceControl::getSurface returned null\n");
        return false;
    }
    surface_obj_ = surf.pointer;

    // On ARM64 Android, android::Surface inherits ANativeObjectBase<ANativeWindow, Surface, RefBase>,
    // so the ANativeWindow subobject begins at byte offset +0x10 inside android::Surface.
    native_window_ = reinterpret_cast<ANativeWindow*>(reinterpret_cast<uintptr_t>(surf.pointer) + 0x10);
    ANativeWindow_acquire(native_window_);
    fprintf(stderr, "[overlay] SurfaceControl=%p Surface=%p ANativeWindow=%p\n",
            surface_control_, surface_obj_, (void*)native_window_);
    return true;
}

void NativeOverlayWindow::DestroySurface() {
    if (native_window_) {
        ANativeWindow_release(native_window_);
        native_window_ = nullptr;
    }
    surface_obj_ = nullptr;
    if (surface_control_) {
        if (g_syms.sc_disconnect) g_syms.sc_disconnect(surface_control_);
        if (g_syms.dec_strong) g_syms.dec_strong(surface_control_, this);
        surface_control_ = nullptr;
    }
}

bool NativeOverlayWindow::InitEGL() {
    egl_display_ = eglGetDisplay(EGL_DEFAULT_DISPLAY);
    if (egl_display_ == EGL_NO_DISPLAY) {
        fprintf(stderr, "[overlay] eglGetDisplay failed: 0x%x\n", eglGetError());
        return false;
    }
    EGLint major = 0, minor = 0;
    if (!eglInitialize(egl_display_, &major, &minor)) {
        fprintf(stderr, "[overlay] eglInitialize failed: 0x%x\n", eglGetError());
        return false;
    }

    // Try RGBA8888 ES3 -> RGBA8888 ES2 -> 32-bit ES2 fallback (matches ANativeWindowCreator)
    const EGLint attribs_es3[] = {
        EGL_SURFACE_TYPE, EGL_WINDOW_BIT,
        EGL_RENDERABLE_TYPE, EGL_OPENGL_ES3_BIT,
        EGL_RED_SIZE, 8,
        EGL_GREEN_SIZE, 8,
        EGL_BLUE_SIZE, 8,
        EGL_ALPHA_SIZE, 8,
        EGL_DEPTH_SIZE, 0,
        EGL_STENCIL_SIZE, 0,
        EGL_NONE
    };
    const EGLint attribs_es2_rgba[] = {
        EGL_SURFACE_TYPE, EGL_WINDOW_BIT,
        EGL_RENDERABLE_TYPE, EGL_OPENGL_ES2_BIT,
        EGL_RED_SIZE, 8,
        EGL_GREEN_SIZE, 8,
        EGL_BLUE_SIZE, 8,
        EGL_ALPHA_SIZE, 8,
        EGL_DEPTH_SIZE, 16,
        EGL_STENCIL_SIZE, 8,
        EGL_NONE
    };
    const EGLint attribs_es2_compat[] = {
        EGL_SURFACE_TYPE, EGL_WINDOW_BIT,
        EGL_RENDERABLE_TYPE, EGL_OPENGL_ES2_BIT,
        EGL_BLUE_SIZE, 5,
        EGL_GREEN_SIZE, 6,
        EGL_RED_SIZE, 5,
        EGL_BUFFER_SIZE, 32,
        EGL_DEPTH_SIZE, 16,
        EGL_STENCIL_SIZE, 8,
        EGL_NONE
    };

    const EGLint* candidates[] = { attribs_es3, attribs_es2_rgba, attribs_es2_compat };
    EGLint numConfigs = 0;
    bool chosen = false;
    for (int i = 0; i < 3; ++i) {
        if (eglChooseConfig(egl_display_, candidates[i], &egl_config_, 1, &numConfigs) && numConfigs >= 1) {
            fprintf(stderr, "[overlay] eglChooseConfig succeeded on profile #%d (EGL %d.%d)\n", i, major, minor);
            chosen = true;
            break;
        }
    }
    if (!chosen) {
        fprintf(stderr, "[overlay] eglChooseConfig failed on all profiles: 0x%x\n", eglGetError());
        return false;
    }

    EGLint format = 0;
    eglGetConfigAttrib(egl_display_, egl_config_, EGL_NATIVE_VISUAL_ID, &format);
    ANativeWindow_setBuffersGeometry(native_window_, 0, 0, format);

    const EGLint ctxAttribs3[] = { EGL_CONTEXT_CLIENT_VERSION, 3, EGL_NONE };
    const EGLint ctxAttribs2[] = { EGL_CONTEXT_CLIENT_VERSION, 2, EGL_NONE };
    egl_context_ = eglCreateContext(egl_display_, egl_config_, EGL_NO_CONTEXT, ctxAttribs3);
    if (egl_context_ != EGL_NO_CONTEXT) {
        gl_major_ = 3;
    } else {
        fprintf(stderr, "[overlay] GLES3 context failed (0x%x), falling back to GLES2\n", eglGetError());
        egl_context_ = eglCreateContext(egl_display_, egl_config_, EGL_NO_CONTEXT, ctxAttribs2);
        gl_major_ = 2;
    }
    if (egl_context_ == EGL_NO_CONTEXT) {
        fprintf(stderr, "[overlay] eglCreateContext failed: 0x%x\n", eglGetError());
        return false;
    }

    egl_surface_ = eglCreateWindowSurface(egl_display_, egl_config_, native_window_, nullptr);
    if (egl_surface_ == EGL_NO_SURFACE) {
        fprintf(stderr, "[overlay] eglCreateWindowSurface failed: 0x%x\n", eglGetError());
        return false;
    }

    if (!eglMakeCurrent(egl_display_, egl_surface_, egl_surface_, egl_context_)) {
        fprintf(stderr, "[overlay] eglMakeCurrent failed: 0x%x\n", eglGetError());
        return false;
    }
    eglSwapInterval(egl_display_, 1);
    return true;
}

void NativeOverlayWindow::DestroyEGL() {
    if (egl_display_ != EGL_NO_DISPLAY) {
        eglMakeCurrent(egl_display_, EGL_NO_SURFACE, EGL_NO_SURFACE, EGL_NO_CONTEXT);
        if (egl_surface_ != EGL_NO_SURFACE) {
            eglDestroySurface(egl_display_, egl_surface_);
            egl_surface_ = EGL_NO_SURFACE;
        }
        if (egl_context_ != EGL_NO_CONTEXT) {
            eglDestroyContext(egl_display_, egl_context_);
            egl_context_ = EGL_NO_CONTEXT;
        }
        eglTerminate(egl_display_);
        egl_display_ = EGL_NO_DISPLAY;
    }
}

bool NativeOverlayWindow::Init(const char* name) {
    name_ = name ? name : "QuickAgentOverlay";
    android_sdk_ = GetAndroidSDK();
    android_release_ = GetAndroidReleaseMajor();
    if (!ResolveLibGuiSymbols()) return false;
    if (!QueryDisplayMetrics(metrics_)) return false;
    if (!CreateSurface(metrics_.width, metrics_.height, name_)) return false;
    if (!InitEGL()) return false;
    fprintf(stderr, "[overlay] SurfaceFlinger GLES%d overlay ready: %dx%d (ori=%d, sdk=%d, rel=%d)\n",
            gl_major_, metrics_.width, metrics_.height, metrics_.orientation, android_sdk_, android_release_);
    return true;
}

bool NativeOverlayWindow::CheckResize() {
    DisplayMetricsInfo next;
    if (!QueryDisplayMetrics(next)) return false;
    if (next.width == metrics_.width && next.height == metrics_.height && next.orientation == metrics_.orientation) {
        return false;
    }
    metrics_ = next;
    if (egl_display_ != EGL_NO_DISPLAY && egl_surface_ != EGL_NO_SURFACE) {
        eglMakeCurrent(egl_display_, EGL_NO_SURFACE, EGL_NO_SURFACE, EGL_NO_CONTEXT);
        eglDestroySurface(egl_display_, egl_surface_);
        egl_surface_ = EGL_NO_SURFACE;
    }
    DestroySurface();
    if (!CreateSurface(metrics_.width, metrics_.height, name_)) return false;
    EGLint format = 0;
    eglGetConfigAttrib(egl_display_, egl_config_, EGL_NATIVE_VISUAL_ID, &format);
    ANativeWindow_setBuffersGeometry(native_window_, 0, 0, format);
    egl_surface_ = eglCreateWindowSurface(egl_display_, egl_config_, native_window_, nullptr);
    if (egl_surface_ == EGL_NO_SURFACE) return false;
    eglMakeCurrent(egl_display_, egl_surface_, egl_surface_, egl_context_);
    eglSwapInterval(egl_display_, 1);
    return true;
}

void NativeOverlayWindow::BeginFrame() {
    glViewport(0, 0, metrics_.width, metrics_.height);
    glClearColor(0.0f, 0.0f, 0.0f, 0.0f);
    glClear(GL_COLOR_BUFFER_BIT);
}

void NativeOverlayWindow::EndFrame() {
    if (egl_display_ != EGL_NO_DISPLAY && egl_surface_ != EGL_NO_SURFACE) {
        eglSwapBuffers(egl_display_, egl_surface_);
    }
}

void NativeOverlayWindow::Destroy() {
    DestroyEGL();
    DestroySurface();
    if (client_) {
        if (g_syms.dec_strong) g_syms.dec_strong(client_, client_);
        client_ = nullptr;
    }
}
