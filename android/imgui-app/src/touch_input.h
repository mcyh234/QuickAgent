#pragma once

#include <atomic>
#include <functional>
#include <mutex>
#include <thread>
#include <vector>

struct TouchStateSnapshot {
    float x = 0.0f;
    float y = 0.0f;
    bool down = false;
    bool captured_by_ui = false;
};

class TouchRouter {
public:
    static constexpr int kKeyEmergencyStop = 9999;

    using HitTestFn = std::function<bool(float x, float y)>;
    using KeyFn = std::function<void(int keycode)>;

    TouchRouter() = default;
    ~TouchRouter();

    void SetDisplayGeometry(int phys_w, int phys_h, int orientation);
    bool Start(HitTestFn hit_test, KeyFn on_volume_key);
    void ReleaseGrabNow();
    void Stop();

    TouchStateSnapshot Snapshot();

private:
    void TouchLoop(int ev_fd, int uinput_fd, int min_x, int max_x, int min_y, int max_y);
    void KeyLoop(int ev_fd);
    void MapToScreen(int raw_x, int raw_y, int min_x, int max_x, int min_y, int max_y, float& sx, float& sy);

    std::atomic<bool> running_{false};
    std::atomic<int> phys_w_{1080};
    std::atomic<int> phys_h_{2400};
    std::atomic<int> orientation_{0};
    std::atomic<bool> vol_up_held_{false};
    std::atomic<bool> vol_down_held_{false};
    std::atomic<bool> emergency_fired_{false};
    std::atomic<int64_t> vol_down_since_ms_{0};

    HitTestFn hit_test_;
    KeyFn on_key_;

    std::vector<std::thread> threads_;
    std::vector<int> fds_;
    std::atomic<int> touch_fd_{-1};
    int uinput_fd_ = -1;

    std::mutex state_mu_;
    TouchStateSnapshot snap_;
};
