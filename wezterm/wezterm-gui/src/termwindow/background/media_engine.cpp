// AIgentum: Windows Media Foundation frame server. All device/engine calls
// run on one decoder thread. The notification object owns no window state.
#include <windows.h>
#include <d3d11.h>
#include <d3d10.h>
#include <mfapi.h>
#include <mfmediaengine.h>
#include <wrl.h>
#include <algorithm>
#include <new>

using Microsoft::WRL::ComPtr;

class Events final : public Microsoft::WRL::RuntimeClass<
    Microsoft::WRL::RuntimeClassFlags<Microsoft::WRL::ClassicCom>, IMFMediaEngineNotify> {
public:
    HRESULT STDMETHODCALLTYPE EventNotify(DWORD event, DWORD_PTR param, DWORD) override {
        if (event == MF_MEDIA_ENGINE_EVENT_NOTIFYSTABLESTATE)
            SetEvent(reinterpret_cast<HANDLE>(param));
        return S_OK;
    }
};

#define CHECK_HR(expr) do { HRESULT result = (expr); if (FAILED(result)) return result; } while (0)

struct Player {
    ComPtr<ID3D11Device> device;
    ComPtr<ID3D11DeviceContext> context;
    ComPtr<IMFMediaEngine> engine;
    ComPtr<ID3D11Texture2D> texture, staging;
    UINT width = 0, height = 0;
    bool paused = false;

    HRESULT open(const wchar_t* url, HMODULE mf) {
        auto createManager = reinterpret_cast<decltype(&MFCreateDXGIDeviceManager)>(
            GetProcAddress(mf, "MFCreateDXGIDeviceManager"));
        auto createAttributes = reinterpret_cast<decltype(&MFCreateAttributes)>(
            GetProcAddress(mf, "MFCreateAttributes"));
        if (!createManager || !createAttributes) return E_NOTIMPL;
        CHECK_HR(D3D11CreateDevice(nullptr, D3D_DRIVER_TYPE_HARDWARE, nullptr,
            D3D11_CREATE_DEVICE_VIDEO_SUPPORT | D3D11_CREATE_DEVICE_BGRA_SUPPORT,
            nullptr, 0, D3D11_SDK_VERSION, &device, nullptr, &context));
        ComPtr<ID3D10Multithread> threadSafety;
        CHECK_HR(device.As(&threadSafety));
        threadSafety->SetMultithreadProtected(TRUE);
        ComPtr<IMFDXGIDeviceManager> manager;
        UINT token = 0;
        CHECK_HR(createManager(&token, &manager));
        CHECK_HR(manager->ResetDevice(device.Get(), token));
        ComPtr<IMFAttributes> attrs;
        CHECK_HR(createAttributes(&attrs, 3));
        auto events = Microsoft::WRL::Make<Events>();
        if (!events) return E_OUTOFMEMORY;
        CHECK_HR(attrs->SetUnknown(MF_MEDIA_ENGINE_CALLBACK, events.Get()));
        CHECK_HR(attrs->SetUnknown(MF_MEDIA_ENGINE_DXGI_MANAGER, manager.Get()));
        CHECK_HR(attrs->SetUINT32(MF_MEDIA_ENGINE_VIDEO_OUTPUT_FORMAT, DXGI_FORMAT_B8G8R8A8_UNORM));
        ComPtr<IMFMediaEngineClassFactory> factory;
        CHECK_HR(CoCreateInstance(CLSID_MFMediaEngineClassFactory, nullptr,
            CLSCTX_INPROC_SERVER, IID_PPV_ARGS(&factory)));
        CHECK_HR(factory->CreateInstance(MF_MEDIA_ENGINE_DISABLE_LOCAL_PLUGINS, attrs.Get(), &engine));
        CHECK_HR(engine->SetMuted(TRUE));
        CHECK_HR(engine->SetLoop(TRUE));
        BSTR source = SysAllocString(url);
        if (!source) return E_OUTOFMEMORY;
        HRESULT hr = engine->SetSource(source);
        SysFreeString(source);
        CHECK_HR(hr);
        return engine->Play();
    }

    HRESULT prepare() {
        DWORD w = 0, h = 0;
        if (FAILED(engine->GetNativeVideoSize(&w, &h)) || !w || !h) return S_FALSE;
        double scale = (std::min)(1.0, 1280.0 / (std::max)(w,h));
        width = (std::max)(1u, static_cast<UINT>(w * scale));
        height = (std::max)(1u, static_cast<UINT>(h * scale));
        D3D11_TEXTURE2D_DESC desc = {};
        desc.Width = width;
        desc.Height = height;
        desc.MipLevels = desc.ArraySize = desc.SampleDesc.Count = 1;
        desc.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
        desc.BindFlags = D3D11_BIND_RENDER_TARGET | D3D11_BIND_SHADER_RESOURCE;
        CHECK_HR(device->CreateTexture2D(&desc, nullptr, &texture));
        desc.BindFlags = 0;
        desc.Usage = D3D11_USAGE_STAGING;
        desc.CPUAccessFlags = D3D11_CPU_ACCESS_READ;
        return device->CreateTexture2D(&desc, nullptr, &staging);
    }

    HRESULT poll(unsigned char* rgba, size_t capacity, UINT* w, UINT* h, double* time) {
        if (paused) {
            CHECK_HR(engine->Play());
            paused = false;
        }
        ComPtr<IMFMediaError> error;
        if (SUCCEEDED(engine->GetError(&error)) && error) {
            HRESULT code = error->GetExtendedErrorCode();
            return FAILED(code) ? code : E_FAIL;
        }
        LONGLONG stamp;
        HRESULT hr = engine->OnVideoStreamTick(&stamp);
        if (hr != S_OK) return hr;
        if (!staging) {
            hr = prepare();
            if (hr != S_OK) return hr;
        }
        if (static_cast<size_t>(width) * height * 4 > capacity) return E_INVALIDARG;
        RECT rect = {0, 0, static_cast<LONG>(width), static_cast<LONG>(height)};
        MFVideoNormalizedRect full = {0, 0, 1, 1};
        MFARGB black = {0, 0, 0, 255};
        CHECK_HR(engine->TransferVideoFrame(texture.Get(), &full, &rect, &black));
        context->CopyResource(staging.Get(), texture.Get());
        D3D11_MAPPED_SUBRESOURCE map = {};
        CHECK_HR(context->Map(staging.Get(), 0, D3D11_MAP_READ, 0, &map));
        for (UINT y=0; y<height; ++y) {
            auto src = static_cast<const BYTE*>(map.pData) + y * map.RowPitch;
            for (UINT x=0; x<width; ++x, src+=4, rgba+=4) {
                rgba[0]=src[2]; rgba[1]=src[1]; rgba[2]=src[0]; rgba[3]=255;
            }
        }
        context->Unmap(staging.Get(), 0);
        *w = width;
        *h = height;
        *time = engine->GetCurrentTime();
        return S_OK;
    }

    ~Player() { if (engine) engine->Shutdown(); }
};

// Resolve MF dynamically so editions of Windows without Media Feature Pack
// can still launch a normal terminal and use the FFmpeg fallback.
struct Session {
    HMODULE mf = nullptr;
    decltype(&MFShutdown) shutdown = nullptr;
    bool initialized = false;
    Player* player = nullptr;

    ~Session() {
        delete player;
        if (shutdown) shutdown();
        if (mf) FreeLibrary(mf);
        if (initialized) CoUninitialize();
    }
    HRESULT start(const wchar_t* url) {
        CHECK_HR(CoInitializeEx(nullptr, COINIT_MULTITHREADED));
        initialized = true;
        mf = LoadLibraryExW(L"mfplat.dll", nullptr, LOAD_LIBRARY_SEARCH_SYSTEM32);
        if (!mf) return E_NOTIMPL;
        auto startup = reinterpret_cast<decltype(&MFStartup)>(GetProcAddress(mf, "MFStartup"));
        auto stop = reinterpret_cast<decltype(&MFShutdown)>(GetProcAddress(mf, "MFShutdown"));
        if (!startup || !stop) return E_NOTIMPL;
        CHECK_HR(startup(MF_VERSION, MFSTARTUP_FULL));
        shutdown = stop;
        player = new(std::nothrow) Player;
        return player ? player->open(url,mf) : E_OUTOFMEMORY;
    }
};

extern "C" HRESULT ag_video_open(const wchar_t* url, Session** result) {
    auto session = new(std::nothrow) Session;
    if (!session) return E_OUTOFMEMORY;
    HRESULT hr = session->start(url);
    if (FAILED(hr)) delete session;
    else *result = session;
    return hr;
}
extern "C" HRESULT ag_video_poll(Session* session, unsigned char* rgba, size_t capacity, UINT* w, UINT* h, double* time) {
    return session->player->poll(rgba,capacity,w,h,time);
}
extern "C" void ag_video_pause(Session* session) {
    if (!session->player->paused) {
        session->player->engine->Pause();
        session->player->paused = true;
    }
}
extern "C" void ag_video_close(Session* session) { delete session; }
