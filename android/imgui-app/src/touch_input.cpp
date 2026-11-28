#include "touch_input.h"

#include <chrono>
#include <cstdio>
#include <cstring>
#include <dirent.h>
#include <fcntl.h>
#include <linux/input.h>
#include <linux/uinput.h>
#include <poll.h>
#include <string>
#include <sys/ioctl.h>
#include <unistd.h>

namespace {

#define BITS_PER_LONG (sizeof(long) * 8)
#define NBITS(x) ((((x) - 1) / BITS_PER_LONG) + 1)
#define TEST_BIT(bit, array) ((array[(bit) / BITS_PER_LONG] >> ((bit) % BITS_PER_LONG)) & 1)

bool HasEventBit(int fd, int evType, int code) {
    unsigned long evBits[NBITS(EV_MAX)]{};
    if (ioctl(fd, EVIOCGBIT(0, sizeof(evBits)), evBits) < 0) return false;
    if (!TEST_BIT(evType, evBits)) return false;
    unsigned long codeBits[NBITS(KEY_MAX)]{};
    if (ioctl(fd, EVIOCGBIT(evType, sizeof(codeBits)), codeBits) < 0) return false;
    return TEST_BIT(code, codeBits) != 0;
}

int CreateTouchRelayUinput(int src_fd) {
    int ufd = open("/dev/uinput", O_WRONLY | O_NONBLOCK);
    if (ufd < 0) ufd = open("/dev/input/uinput", O_WRONLY | O_NONBLOCK);
    if (ufd < 0) return -1;

    ioctl(ufd, UI_SET_EVBIT, EV_SYN);
    ioctl(ufd, UI_SET_EVBIT, EV_KEY);
    ioctl(ufd, UI_SET_EVBIT, EV_ABS);
    ioctl(ufd, UI_SET_KEYBIT, BTN_TOUCH);
    ioctl(ufd, UI_SET_PROPBIT, INPUT_PROP_DIRECT);

    struct uinput_user_dev udev{};
    snprintf(udev.name, UINPUT_MAX_NAME_SIZE, "QuickAgent touch relay");
    udev.id.bustype = BUS_VIRTUAL;
    udev.id.vendor = 0x18d1;
    udev.id.product = 0x4ee8;
    udev.id.version = 1;

    const int absCodes[] = {
        ABS_MT_SLOT, ABS_MT_TRACKING_ID, ABS_MT_POSITION_X, ABS_MT_POSITION_Y,
        ABS_MT_TOUCH_MAJOR, ABS_MT_WIDTH_MAJOR, ABS_MT_PRESSURE, ABS_X, ABS_Y
    };
    for (int code : absCodes) {
        if (HasEventBit(src_fd, EV_ABS, code)) {
            ioctl(ufd, UI_SET_ABSBIT, code);
            struct input_absinfo info{};
            if (ioctl(src_fd, EVIOCGABS(code), &info) == 0) {
                udev.absmin[code] = info.minimum;
                udev.absmax[code] = info.maximum;
                udev.absfuzz[code] = info.fuzz;
                udev.absflat[code] = info.flat;
            }
        }
    }

    if (write(ufd, &udev, sizeof(udev)) != (ssize_t)sizeof(udev)) {
        close(ufd);
        return -1;
    }
    if (ioctl(ufd, UI_DEV_CREATE) < 0) {
        close(ufd);
        return -1;
    }
    return ufd;
}

} // namespace

TouchRouter::~TouchRouter() {
    Stop();
}

void TouchRouter::SetDisplayGeometry(int phys_w, int phys_h, int orientation) {
    if (phys_w > 0) phys_w_.store(phys_w);
    if (phys_h > 0) phys_h_.store(phys_h);
    orientation_.store(orientation);
}

bool TouchRouter::Start(HitTestFn hit_test, KeyFn on_volume_key) {
    hit_test_ = std::move(hit_test);
    on_key_ = std::move(on_volume_key);
    running_.store(true);

    DIR* dir = opendir("/dev/input");
    if (!dir) return false;

    int touch_fd = -1;
    int min_x = 0, max_x = 1080, min_y = 0, max_y = 2400;

    struct dirent* ent;
    while ((ent = readdir(dir)) != nullptr) {
        if (strncmp(ent->d_name, "event", 5) != 0) continue;
        std::string path = std::string("/dev/input/") + ent->d_name;
        int fd = open(path.c_str(), O_RDONLY | O_NONBLOCK);
        if (fd < 0) continue;

        char name[128]{};
        ioctl(fd, EVIOCGNAME(sizeof(name) - 1), name);
        // Never grab our own virtual touch relays or PC remote virtual touchscreen!
        if (strstr(name, "QuickAgent") != nullptr) {
            close(fd);
            continue;
        }

        if (touch_fd < 0 && HasEventBit(fd, EV_ABS, ABS_MT_POSITION_X) && HasEventBit(fd, EV_ABS, ABS_MT_POSITION_Y)) {
            struct input_absinfo ax{}, ay{};
            if (ioctl(fd, EVIOCGABS(ABS_MT_POSITION_X), &ax) == 0 &&
                ioctl(fd, EVIOCGABS(ABS_MT_POSITION_Y), &ay) == 0 &&
                ax.maximum > ax.minimum && ay.maximum > ay.minimum) {
                touch_fd = fd;
                min_x = ax.minimum; max_x = ax.maximum;
                min_y = ay.minimum; max_y = ay.maximum;
                fprintf(stderr, "[touch] bound physical touchscreen %s (%s) [%d..%d x %d..%d]\n",
                        path.c_str(), name, min_x, max_x, min_y, max_y);
                continue;
            }
        }

        if (HasEventBit(fd, EV_KEY, KEY_VOLUMEUP) || HasEventBit(fd, EV_KEY, KEY_VOLUMEDOWN)) {
            fprintf(stderr, "[touch] bound volume key device %s (%s)\n", path.c_str(), name);
            fds_.push_back(fd);
            threads_.emplace_back(&TouchRouter::KeyLoop, this, fd);
            continue;
        }
        close(fd);
    }
    closedir(dir);

    if (touch_fd >= 0) {
        touch_fd_.store(touch_fd);
        fds_.push_back(touch_fd);
        uinput_fd_ = CreateTouchRelayUinput(touch_fd);
        if (uinput_fd_ >= 0) {
            if (ioctl(touch_fd, EVIOCGRAB, 1) < 0) {
                fprintf(stderr, "[touch] EVIOCGRAB failed; running passive touch read\n");
                ioctl(uinput_fd_, UI_DEV_DESTROY);
                close(uinput_fd_);
                uinput_fd_ = -1;
            } else {
                fprintf(stderr, "[touch] exclusive grab + QuickAgent touch relay active\n");
            }
        }
        threads_.emplace_back(&TouchRouter::TouchLoop, this, touch_fd, uinput_fd_, min_x, max_x, min_y, max_y);
    } else {
        fprintf(stderr, "[touch] warning: no physical touchscreen found\n");
    }
    return true;
}

void TouchRouter::ReleaseGrabNow() {
    int tfd = touch_fd_.load();
    if (tfd >= 0) {
        ioctl(tfd, EVIOCGRAB, 0);
    }
}

void TouchRouter::Stop() {
    ReleaseGrabNow();
    running_.store(false);
    for (auto& t : threads_) {
        if (t.joinable()) t.join();
    }
    threads_.clear();
    touch_fd_.store(-1);
    for (int fd : fds_) {
        ioctl(fd, EVIOCGRAB, 0);
        close(fd);
    }
    fds_.clear();
    if (uinput_fd_ >= 0) {
        ioctl(uinput_fd_, UI_DEV_DESTROY);
        close(uinput_fd_);
        uinput_fd_ = -1;
    }
}

TouchStateSnapshot TouchRouter::Snapshot() {
    std::lock_guard<std::mutex> lk(state_mu_);
    return snap_;
}

void TouchRouter::MapToScreen(int raw_x, int raw_y, int min_x, int max_x, int min_y, int max_y, float& sx, float& sy) {
    float nx = (float)(raw_x - min_x) / (float)(max_x - min_x);
    float ny = (float)(raw_y - min_y) / (float)(max_y - min_y);
    if (nx < 0.0f) nx = 0.0f; else if (nx > 1.0f) nx = 1.0f;
    if (ny < 0.0f) ny = 0.0f; else if (ny > 1.0f) ny = 1.0f;

    int pw = phys_w_.load();
    int ph = phys_h_.load();
    int ori = orientation_.load();
    switch (ori) {
        case 1: // 90 deg CCW
            sx = ny * ph;
            sy = (1.0f - nx) * pw;
            break;
        case 2: // 180 deg
            sx = (1.0f - nx) * pw;
            sy = (1.0f - ny) * ph;
            break;
        case 3: // 270 deg CCW
            sx = (1.0f - ny) * ph;
            sy = nx * pw;
            break;
        default: // 0 deg portrait
            sx = nx * pw;
            sy = ny * ph;
            break;
    }
}

void TouchRouter::TouchLoop(int ev_fd, int uinput_fd, int min_x, int max_x, int min_y, int max_y) {
    int cur_slot = 0;
    int slot0_raw_x = 0, slot0_raw_y = 0;
    bool slot0_down = false;
    bool prev_slot0_down = false;
    bool captured_ui = false;
    std::vector<struct input_event> frame_buf;
    frame_buf.reserve(32);

    while (running_.load()) {
        struct pollfd pfd{ev_fd, POLLIN, 0};
        int ret = poll(&pfd, 1, 50);
        if (ret <= 0) continue;

        struct input_event ev{};
        while (read(ev_fd, &ev, sizeof(ev)) == (ssize_t)sizeof(ev)) {
            frame_buf.push_back(ev);

            if (ev.type == EV_ABS) {
                if (ev.code == ABS_MT_SLOT) {
                    cur_slot = ev.value;
                } else if (cur_slot == 0) {
                    if (ev.code == ABS_MT_TRACKING_ID) {
                        slot0_down = (ev.value >= 0);
                    } else if (ev.code == ABS_MT_POSITION_X) {
                        slot0_raw_x = ev.value;
                    } else if (ev.code == ABS_MT_POSITION_Y) {
                        slot0_raw_y = ev.value;
                    }
                }
            } else if (ev.type == EV_KEY && ev.code == BTN_TOUCH) {
                if (ev.value == 0) slot0_down = false;
            } else if (ev.type == EV_SYN && ev.code == SYN_REPORT) {
                float sx = 0, sy = 0;
                MapToScreen(slot0_raw_x, slot0_raw_y, min_x, max_x, min_y, max_y, sx, sy);

                if (slot0_down && !prev_slot0_down) {
                    captured_ui = hit_test_ ? hit_test_(sx, sy) : false;
                }

                if (captured_ui) {
                    std::lock_guard<std::mutex> lk(state_mu_);
                    snap_.x = sx;
                    snap_.y = sy;
                    snap_.down = slot0_down;
                    snap_.captured_by_ui = true;
                } else {
                    if (uinput_fd >= 0 && !frame_buf.empty()) {
                        (void)write(uinput_fd, frame_buf.data(), frame_buf.size() * sizeof(struct input_event));
                    }
                    std::lock_guard<std::mutex> lk(state_mu_);
                    snap_.down = false;
                    snap_.captured_by_ui = false;
                }

                if (!slot0_down && prev_slot0_down) {
                    if (captured_ui) {
                        std::lock_guard<std::mutex> lk(state_mu_);
                        snap_.x = sx;
                        snap_.y = sy;
                        snap_.down = false;
                        snap_.captured_by_ui = false;
                    }
                    captured_ui = false;
                }
                prev_slot0_down = slot0_down;
                frame_buf.clear();
            }
        }
    }
}

void TouchRouter::KeyLoop(int ev_fd) {
    auto nowMs = []() -> int64_t {
        using namespace std::chrono;
        return duration_cast<milliseconds>(steady_clock::now().time_since_epoch()).count();
    };

    while (running_.load()) {
        struct pollfd pfd{ev_fd, POLLIN, 0};
        int ret = poll(&pfd, 1, 80);

        // Long-press Volume Down (>= 1.0s) triggers emergency stop cleanly
        if (vol_down_held_.load()) {
            int64_t startMs = vol_down_since_ms_.load();
            if (startMs > 0 && (nowMs() - startMs) >= 1000 && !emergency_fired_.exchange(true)) {
                fprintf(stderr, "[touch] Volume Down long-press emergency stop triggered!\n");
                if (on_key_) on_key_(kKeyEmergencyStop);
            }
        }

        if (ret <= 0) continue;
        struct input_event ev{};
        while (read(ev_fd, &ev, sizeof(ev)) == (ssize_t)sizeof(ev)) {
            if (ev.type != EV_KEY) continue;
            if (ev.code == KEY_VOLUMEUP) {
                if (ev.value == 1) {
                    vol_up_held_.store(true);
                    if (vol_down_held_.load() && !emergency_fired_.exchange(true)) {
                        fprintf(stderr, "[touch] VolUp+VolDown combo emergency stop triggered!\n");
                        if (on_key_) on_key_(kKeyEmergencyStop);
                    } else if (on_key_) {
                        on_key_(KEY_VOLUMEUP);
                    }
                } else if (ev.value == 0) {
                    vol_up_held_.store(false);
                    if (!vol_down_held_.load()) emergency_fired_.store(false);
                }
            } else if (ev.code == KEY_VOLUMEDOWN) {
                if (ev.value == 1) {
                    vol_down_held_.store(true);
                    vol_down_since_ms_.store(nowMs());
                    if (vol_up_held_.load() && !emergency_fired_.exchange(true)) {
                        fprintf(stderr, "[touch] VolUp+VolDown combo emergency stop triggered!\n");
                        if (on_key_) on_key_(kKeyEmergencyStop);
                    } else if (on_key_) {
                        on_key_(KEY_VOLUMEDOWN);
                    }
                } else if (ev.value == 0) {
                    vol_down_held_.store(false);
                    vol_down_since_ms_.store(0);
                    if (!vol_up_held_.load()) emergency_fired_.store(false);
                }
            }
        }
    }
}
