// iOS 原生橋接（Objective-C++）。
//
// 1. 以 gomobile 產生的 `Mobile.xcframework` 在 App 進程內啟動 Go 後端
//    （`MobileStart`），取得 kernel 配發的埠號後呼叫 Rust 的 `gitnotea_set_api_port`；
// 2. 提供附件開啟、下載儲存、列印、分享 PDF、狀態列主題等原生能力給 Rust command。
//
// 所有 UI 操作都切回主執行緒；Rust 端以 C callback 等待非同步結果（字串協定見 mobile.rs）。

#import <UIKit/UIKit.h>
#import <WebKit/WebKit.h>
#import <QuickLook/QuickLook.h>

#include <stdlib.h>
#include <string.h>
#include <math.h>

// 直接宣告 gomobile 產生的 Objective-C API，避免在 Objective-C++ 裡匯入含 `@import`
// 的 Mobile 標頭（需要 C++ modules，且會讓 Tauri 模板的編譯設定變複雜）。
FOUNDATION_EXPORT BOOL MobileStart(NSString *_Nullable dataDir,
                                   NSString *_Nullable vaultPath,
                                   long *_Nullable ret0_,
                                   NSError *_Nullable *_Nullable error);
FOUNDATION_EXPORT BOOL MobileStop(NSError *_Nullable *_Nullable error);

extern "C" void gitnotea_set_api_port(uint16_t port);
extern "C" void gitnotea_set_insets(uint32_t top, uint32_t bottom, uint32_t left, uint32_t right);

typedef void (*GNCRustCallback)(void *ctx, const char *result);

// 由 Rust（mobile.rs）匯出的註冊函式。Rust 端無法在 cdylib 階段連結 App 的 ObjC 符號，
// 因此反過來由這裡在 +load 時把函式指標交給 Rust。
typedef struct {
  void *open_attachment;
  void *save_file;
  void *print_pdf;
  void *share_pdf;
  void *set_dark;
} GNIosBridgeTable;

extern "C" void gitnotea_ios_install_bridge(const GNIosBridgeTable *table);

extern "C" void gitnotea_ios_open_attachment(const char *fileName,
                                             const char *mimeType,
                                             const char *dataBase64,
                                             void *ctx,
                                             GNCRustCallback cb);
extern "C" void gitnotea_ios_save_file(const char *fileName,
                                       const char *mimeType,
                                       const char *dataBase64,
                                       void *ctx,
                                       GNCRustCallback cb);
extern "C" void gitnotea_ios_print_pdf(const char *html,
                                       const char *jobName,
                                       void *ctx,
                                       GNCRustCallback cb);
extern "C" void gitnotea_ios_share_pdf(const char *html,
                                       const char *jobName,
                                       void *ctx,
                                       GNCRustCallback cb);
extern "C" void gitnotea_ios_set_system_bars_dark(bool dark);

static GNIosBridgeTable gBridgeTable;

static NSString *const kGNOpenDirName = @"GitNoteA-open";
static NSString *const kGNShareDirName = @"GitNoteA-share";
static NSString *const kGNExportDirName = @"GitNoteA-export";

#pragma mark - Helpers

static void GNPostResult(NSString *status, void *ctx, GNCRustCallback cb) {
  if (!cb) {
    return;
  }
  const char *text = status.UTF8String ?: "";
  char *copy = strdup(text);
  if (!copy) {
    cb(ctx, "");
    return;
  }
  cb(ctx, copy);
  free(copy);
}

static void GNRunOnMain(dispatch_block_t block) {
  if ([NSThread isMainThread]) {
    block();
  } else {
    dispatch_async(dispatch_get_main_queue(), block);
  }
}

static NSString *GNSafeFileName(NSString *raw, NSString *fallback) {
  NSString *name = [raw lastPathComponent] ?: @"";
  name = [name stringByReplacingOccurrencesOfString:@"/" withString:@"_"];
  name = [name stringByReplacingOccurrencesOfString:@"\\" withString:@"_"];
  name = [name stringByReplacingOccurrencesOfString:@":" withString:@"_"];
  if (name.length == 0 || [name isEqualToString:@"."] || [name isEqualToString:@".."]) {
    return fallback;
  }
  return name;
}

static NSData *GNDecodeBase64(NSString *base64) {
  if (base64.length == 0) {
    return nil;
  }
  return [[NSData alloc] initWithBase64EncodedString:base64
                                             options:NSDataBase64DecodingIgnoreUnknownCharacters];
}

static UIWindow *GNKeyWindow(void) {
  for (UIScene *scene in UIApplication.sharedApplication.connectedScenes) {
    if (![scene isKindOfClass:[UIWindowScene class]]) {
      continue;
    }
    UIWindowScene *windowScene = (UIWindowScene *)scene;
    if (windowScene.activationState != UISceneActivationStateForegroundActive &&
        windowScene.activationState != UISceneActivationStateForegroundInactive) {
      continue;
    }
    for (UIWindow *window in windowScene.windows) {
      if (window.isKeyWindow) {
        return window;
      }
    }
    if (windowScene.windows.firstObject) {
      return windowScene.windows.firstObject;
    }
  }
  return nil;
}

static UIViewController *GNTopViewController(void) {
  UIViewController *controller = GNKeyWindow().rootViewController;
  while (controller.presentedViewController) {
    controller = controller.presentedViewController;
  }
  return controller;
}

static NSString *GNWriteTempFile(NSString *dirName, NSString *fileName, NSData *data) {
  NSString *dir = [NSTemporaryDirectory() stringByAppendingPathComponent:dirName];
  NSError *dirError = nil;
  if (![[NSFileManager defaultManager] createDirectoryAtPath:dir
                                withIntermediateDirectories:YES
                                                 attributes:nil
                                                      error:&dirError]) {
    NSLog(@"[gitnotea] 建立暫存目錄失敗：%@", dirError);
    return nil;
  }
  NSString *path = [dir stringByAppendingPathComponent:fileName];
  NSError *writeError = nil;
  if (![data writeToFile:path options:NSDataWritingAtomic error:&writeError]) {
    NSLog(@"[gitnotea] 寫入暫存檔失敗：%@", writeError);
    return nil;
  }
  return path;
}

#pragma mark - WebView chrome (no page zoom)

static void GNDisableDoubleTapZoom(UIView *view) {
  for (UIGestureRecognizer *gr in view.gestureRecognizers) {
    if ([gr isKindOfClass:[UITapGestureRecognizer class]]) {
      UITapGestureRecognizer *tap = (UITapGestureRecognizer *)gr;
      if (tap.numberOfTapsRequired >= 2) {
        tap.enabled = NO;
      }
    }
  }
  for (UIView *sub in view.subviews) {
    GNDisableDoubleTapZoom(sub);
  }
}

static void GNLockWebViewZoom(UIView *view) {
  if ([view isKindOfClass:[WKWebView class]]) {
    WKWebView *webView = (WKWebView *)view;
    UIScrollView *scrollView = webView.scrollView;
    scrollView.minimumZoomScale = 1.0;
    scrollView.maximumZoomScale = 1.0;
    scrollView.bouncesZoom = NO;
    scrollView.pinchGestureRecognizer.enabled = NO;
    if (fabs(scrollView.zoomScale - 1.0) > 0.01) {
      [scrollView setZoomScale:1.0 animated:NO];
    }
    GNDisableDoubleTapZoom(webView);
    GNDisableDoubleTapZoom(scrollView);
  }
  for (UIView *sub in view.subviews) {
    GNLockWebViewZoom(sub);
  }
}

static void GNLockAllWebViews(void) {
  GNRunOnMain(^{
    for (UIScene *scene in UIApplication.sharedApplication.connectedScenes) {
      if (![scene isKindOfClass:[UIWindowScene class]]) {
        continue;
      }
      for (UIWindow *window in ((UIWindowScene *)scene).windows) {
        GNLockWebViewZoom(window);
      }
    }
  });
}

static void GNScheduleWebViewLock(void) {
  GNLockAllWebViews();
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(300 * NSEC_PER_MSEC)),
                 dispatch_get_main_queue(), ^{
                   GNLockAllWebViews();
                 });
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(1200 * NSEC_PER_MSEC)),
                 dispatch_get_main_queue(), ^{
                   GNLockAllWebViews();
                 });
  static dispatch_once_t onceToken;
  dispatch_once(&onceToken, ^{
    // WKWebView 在導覽或鍵盤彈出後可能重新打開 pinch；定期鎖回 1×。
    [NSTimer scheduledTimerWithTimeInterval:1.5
                                    repeats:YES
                                      block:^(__unused NSTimer *timer) {
                                        GNLockAllWebViews();
                                      }];
  });
}

#pragma mark - Edge swipe back (iOS interactive-pop 近似)

/*
 * SPA 沒有 UINavigationController，拿不到系統返回鈕／長按歷史。
 * 用螢幕邊緣滑動手勢觸發與 Android 同一套 `window.__WEBNOTE_ANDROID_BACK__()`，
 * 語意＝「拆掉畫面上最上層那一層」。RTL 時改認右邊緣。
 */
@interface GNEdgeBackController : NSObject <UIGestureRecognizerDelegate>
@property (nonatomic, weak) WKWebView *webView;
@property (nonatomic, strong) UIScreenEdgePanGestureRecognizer *leadingEdge;
@property (nonatomic, strong) UIScreenEdgePanGestureRecognizer *trailingEdge;
- (void)attachToWebView:(WKWebView *)webView;
@end

@implementation GNEdgeBackController

- (void)attachToWebView:(WKWebView *)webView {
  if (!webView || self.webView == webView) {
    return;
  }
  if (self.leadingEdge) {
    [self.webView removeGestureRecognizer:self.leadingEdge];
  }
  if (self.trailingEdge) {
    [self.webView removeGestureRecognizer:self.trailingEdge];
  }
  self.webView = webView;

  self.leadingEdge = [[UIScreenEdgePanGestureRecognizer alloc] initWithTarget:self
                                                                        action:@selector(onEdgePan:)];
  self.leadingEdge.edges = UIRectEdgeLeft;
  self.leadingEdge.delegate = self;
  // 預設 cancelsTouchesInView=YES 會在邊緣手勢失敗／競爭時吃掉 WebView 點擊，
  // 症狀是點筆記列沒反應或只閃到空白詳情。邊緣滑回只在 Ended 且位移夠大時才出棧。
  self.leadingEdge.cancelsTouchesInView = NO;
  self.leadingEdge.delaysTouchesBegan = NO;
  self.leadingEdge.delaysTouchesEnded = NO;
  [webView addGestureRecognizer:self.leadingEdge];

  self.trailingEdge = [[UIScreenEdgePanGestureRecognizer alloc] initWithTarget:self
                                                                         action:@selector(onEdgePan:)];
  self.trailingEdge.edges = UIRectEdgeRight;
  self.trailingEdge.delegate = self;
  self.trailingEdge.cancelsTouchesInView = NO;
  self.trailingEdge.delaysTouchesBegan = NO;
  self.trailingEdge.delaysTouchesEnded = NO;
  [webView addGestureRecognizer:self.trailingEdge];
}

- (BOOL)gestureRecognizer:(UIGestureRecognizer *)gestureRecognizer
    shouldRecognizeSimultaneouslyWithGestureRecognizer:(UIGestureRecognizer *)other {
  (void)gestureRecognizer;
  (void)other;
  // 邊緣手勢優先；不與 WebView 捲動同時認，避免橫滑表格／列表誤觸。
  return NO;
}

- (BOOL)gestureRecognizer:(UIGestureRecognizer *)gestureRecognizer
       shouldReceiveTouch:(UITouch *)touch {
  (void)gestureRecognizer;
  (void)touch;
  // 系統相機／相簿／文件選擇器蓋在上面時不要搶手勢。
  UIViewController *top = GNTopViewController();
  if (top.presentedViewController) {
    return NO;
  }
  return YES;
}

- (void)onEdgePan:(UIScreenEdgePanGestureRecognizer *)gr {
  if (gr.state != UIGestureRecognizerStateEnded) {
    return;
  }
  WKWebView *webView = self.webView;
  if (!webView) {
    return;
  }
  CGPoint translation = [gr translationInView:webView];
  CGPoint velocity = [gr velocityInView:webView];
  BOOL fromLeft = (gr.edges == UIRectEdgeLeft);
  CGFloat dx = fromLeft ? translation.x : -translation.x;
  CGFloat vx = fromLeft ? velocity.x : -velocity.x;
  // 與系統 interactive pop 相近：位移夠遠或甩得夠快才出棧。
  BOOL shouldPop = (dx > 72.0) || (dx > 36.0 && vx > 550.0);
  if (!shouldPop) {
    return;
  }
  // 先問頁面是否 RTL，再決定這次邊緣是否有效（左＝LTR、右＝RTL）。
  NSString *edge = fromLeft ? @"leading" : @"trailing";
  NSString *script = [NSString
      stringWithFormat:@"(function(){"
                        "var rtl=false;"
                        "try{"
                        " var d=(document.documentElement.getAttribute('dir')||'').toLowerCase();"
                        " rtl=d==='rtl'||!!document.documentElement.matches(':dir(rtl)');"
                        "}catch(e){}"
                        "var edge='%@';"
                        "if((edge==='leading'&&rtl)||(edge==='trailing'&&!rtl)) return '0';"
                        "try{"
                        " if(typeof window.__WEBNOTE_ANDROID_BACK__==='function'){"
                        "  return window.__WEBNOTE_ANDROID_BACK__()?'1':'0';"
                        " }"
                        "}catch(e){}"
                        "return '0';"
                        "})()",
                      edge];
  [webView evaluateJavaScript:script
            completionHandler:^(id result, NSError *error) {
              if (error) {
                NSLog(@"[gitnotea] 邊緣返回 JS 失敗：%@", error);
              }
              // result=='0'：Android 語意是離開 App；iOS 棧底已由前端吞掉，這裡忽略即可。
              (void)result;
            }];
}

@end

static GNEdgeBackController *gEdgeBackController = nil;

static void GNAttachEdgeBackToView(UIView *view) {
  if ([view isKindOfClass:[WKWebView class]]) {
    if (!gEdgeBackController) {
      gEdgeBackController = [[GNEdgeBackController alloc] init];
    }
    [gEdgeBackController attachToWebView:(WKWebView *)view];
    return;
  }
  for (UIView *sub in view.subviews) {
    GNAttachEdgeBackToView(sub);
  }
}

static void GNAttachEdgeBack(void) {
  GNRunOnMain(^{
    for (UIScene *scene in UIApplication.sharedApplication.connectedScenes) {
      if (![scene isKindOfClass:[UIWindowScene class]]) {
        continue;
      }
      for (UIWindow *window in ((UIWindowScene *)scene).windows) {
        GNAttachEdgeBackToView(window);
      }
    }
  });
}

static void GNScheduleEdgeBack(void) {
  GNAttachEdgeBack();
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(400 * NSEC_PER_MSEC)),
                 dispatch_get_main_queue(), ^{
                   GNAttachEdgeBack();
                 });
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(1500 * NSEC_PER_MSEC)),
                 dispatch_get_main_queue(), ^{
                   GNAttachEdgeBack();
                 });
}

#pragma mark - Safe area insets

static NSInteger gLastInsetTop = -1;
static NSInteger gLastInsetBottom = -1;
static NSInteger gLastInsetLeft = -1;
static NSInteger gLastInsetRight = -1;

static void GNReportInsets(void) {
  GNRunOnMain(^{
    UIWindow *window = GNKeyWindow();
    if (!window) {
      return;
    }
    UIEdgeInsets insets = window.safeAreaInsets;
    // 狀態列在極早期（尚未完成 layout）可能還是 0，退回 statusBarManager 的高度。
    CGFloat top = insets.top;
    if (top <= 0 && window.windowScene) {
      UIStatusBarManager *manager = window.windowScene.statusBarManager;
      if (manager) {
        top = manager.statusBarFrame.size.height;
      }
    }
    NSInteger cssTop = (NSInteger)lround(top);
    NSInteger cssBottom = (NSInteger)lround(insets.bottom);
    NSInteger cssLeft = (NSInteger)lround(insets.left);
    NSInteger cssRight = (NSInteger)lround(insets.right);
    if (cssTop < 0) cssTop = 0;
    if (cssBottom < 0) cssBottom = 0;
    if (cssLeft < 0) cssLeft = 0;
    if (cssRight < 0) cssRight = 0;
    if (cssTop == gLastInsetTop && cssBottom == gLastInsetBottom &&
        cssLeft == gLastInsetLeft && cssRight == gLastInsetRight) {
      return;
    }
    gLastInsetTop = cssTop;
    gLastInsetBottom = cssBottom;
    gLastInsetLeft = cssLeft;
    gLastInsetRight = cssRight;
    NSLog(@"[gitnotea] iOS 安全區域：top=%ld bottom=%ld left=%ld right=%ld",
          (long)cssTop, (long)cssBottom, (long)cssLeft, (long)cssRight);
    gitnotea_set_insets((uint32_t)cssTop, (uint32_t)cssBottom,
                        (uint32_t)cssLeft, (uint32_t)cssRight);
  });
}

static void GNScheduleInsetsReport(void) {
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(100 * NSEC_PER_MSEC)),
                 dispatch_get_main_queue(), ^{
                   GNReportInsets();
                 });
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(600 * NSEC_PER_MSEC)),
                 dispatch_get_main_queue(), ^{
                   GNReportInsets();
                 });
}

#pragma mark - In-process Go backend lifecycle

static BOOL gBackendStarting = NO;
static BOOL gEnsuringBackend = NO;
static long gBackendPort = 0;

@interface GitNoteAIOSBridge : NSObject
@end

/** 在視圖樹裡找 WKWebView（Tauri 殼層只有一個主頁）。 */
static WKWebView *GNFindWebViewInView(UIView *view) {
  if ([view isKindOfClass:[WKWebView class]]) {
    return (WKWebView *)view;
  }
  for (UIView *sub in view.subviews) {
    WKWebView *found = GNFindWebViewInView(sub);
    if (found) {
      return found;
    }
  }
  return nil;
}

static WKWebView *GNMainWebView(void) {
  UIWindow *window = GNKeyWindow();
  return window ? GNFindWebViewInView(window) : nil;
}

static void GNReloadWebView(void) {
  GNRunOnMain(^{
    WKWebView *webView = GNMainWebView();
    if (webView) {
      NSLog(@"[gitnotea] 後端已重啟，重新載入 WebView");
      [webView reload];
    }
  });
}

static void GNDispatchBackendResumed(void) {
  GNRunOnMain(^{
    WKWebView *webView = GNMainWebView();
    if (!webView) {
      return;
    }
    // 前端據此重跑 API 健檢、SSE 重連、invalidate queries。
    [webView evaluateJavaScript:@"window.dispatchEvent(new Event('webnote:backend-resumed'))"
              completionHandler:nil];
  });
}

/**
 * 前景恢復健檢：打 `GET /api/v1/system/status`。
 * iOS 長時間在背景後，Go HTTP server 可能已死但 gBackendPort 仍記著舊埠——
 * 只補送埠號不夠，必須確認真的還聽得見。
 */
static BOOL GNProbeBackend(long port) {
  if (port <= 0) {
    return NO;
  }
  NSString *urlString =
      [NSString stringWithFormat:@"http://127.0.0.1:%ld/api/v1/system/status", port];
  NSURL *url = [NSURL URLWithString:urlString];
  if (!url) {
    return NO;
  }
  NSMutableURLRequest *request = [NSMutableURLRequest requestWithURL:url];
  request.HTTPMethod = @"GET";
  request.timeoutInterval = 1.5;

  dispatch_semaphore_t sem = dispatch_semaphore_create(0);
  __block BOOL ok = NO;
  NSURLSessionDataTask *task = [NSURLSession.sharedSession
      dataTaskWithRequest:request
        completionHandler:^(__unused NSData *data, NSURLResponse *response, NSError *error) {
          NSHTTPURLResponse *http = (NSHTTPURLResponse *)response;
          ok = (error == nil && http.statusCode == 200);
          dispatch_semaphore_signal(sem);
        }];
  [task resume];
  dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(2.0 * NSEC_PER_SEC)));
  return ok;
}

@implementation GitNoteAIOSBridge

+ (void)load {
  gBridgeTable.open_attachment = reinterpret_cast<void *>(&gitnotea_ios_open_attachment);
  gBridgeTable.save_file = reinterpret_cast<void *>(&gitnotea_ios_save_file);
  gBridgeTable.print_pdf = reinterpret_cast<void *>(&gitnotea_ios_print_pdf);
  gBridgeTable.share_pdf = reinterpret_cast<void *>(&gitnotea_ios_share_pdf);
  gBridgeTable.set_dark = reinterpret_cast<void *>(&gitnotea_ios_set_system_bars_dark);
  gitnotea_ios_install_bridge(&gBridgeTable);

  NSNotificationCenter *center = [NSNotificationCenter defaultCenter];
  [center addObserverForName:UIApplicationDidFinishLaunchingNotification
                      object:nil
                       queue:[NSOperationQueue mainQueue]
                  usingBlock:^(__unused NSNotification *note) {
                    [self startBackend];
                    GNScheduleInsetsReport();
                    GNScheduleWebViewLock();
                    GNScheduleEdgeBack();
                  }];
  [center addObserverForName:UIDeviceOrientationDidChangeNotification
                      object:nil
                       queue:[NSOperationQueue mainQueue]
                  usingBlock:^(__unused NSNotification *note) {
                    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(250 * NSEC_PER_MSEC)),
                                   dispatch_get_main_queue(), ^{
                                     GNReportInsets();
                                     GNLockAllWebViews();
                                     GNAttachEdgeBack();
                                   });
                  }];
  [center addObserverForName:UIWindowDidBecomeKeyNotification
                      object:nil
                       queue:[NSOperationQueue mainQueue]
                  usingBlock:^(__unused NSNotification *note) {
                    GNScheduleInsetsReport();
                    GNScheduleWebViewLock();
                    GNScheduleEdgeBack();
                  }];
  [center addObserverForName:UIApplicationDidBecomeActiveNotification
                      object:nil
                       queue:[NSOperationQueue mainQueue]
                  usingBlock:^(__unused NSNotification *note) {
                    // M3：前景恢復要健檢，不能只重送舊埠號。
                    [self ensureBackendHealthy];
                    GNScheduleInsetsReport();
                    GNScheduleWebViewLock();
                    GNScheduleEdgeBack();
                  }];
  [center addObserverForName:UIApplicationWillTerminateNotification
                      object:nil
                       queue:[NSOperationQueue mainQueue]
                  usingBlock:^(__unused NSNotification *note) {
                    NSError *error = nil;
                    MobileStop(&error);
                    if (error) {
                      NSLog(@"[gitnotea] MobileStop 失敗：%@", error);
                    }
                    @synchronized (self) {
                      gBackendPort = 0;
                    }
                  }];
}

+ (void)startBackend {
  @synchronized (self) {
    if (gBackendStarting) {
      return;
    }
    gBackendStarting = YES;
  }
  dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
    [self runMobileStartAndPublishPort:NO];
  });
}

/**
 * 前景恢復：確認內嵌後端仍可連；失敗則 Stop＋Start，並 reload WebView
 *（埠號常會變，前端 ensureApiReady 還快取著舊 base）。
 */
+ (void)ensureBackendHealthy {
  @synchronized (self) {
    if (gEnsuringBackend) {
      return;
    }
    if (gBackendStarting) {
      // 冷啟動時 DidBecomeActive 常與 startBackend 重疊；等啟動完成再健檢一次。
      dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(1200 * NSEC_PER_MSEC)),
                     dispatch_get_main_queue(), ^{
                       [self ensureBackendHealthy];
                     });
      return;
    }
    gEnsuringBackend = YES;
  }

  dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
    long previousPort = 0;
    @synchronized (self) {
      previousPort = gBackendPort;
    }

    if (previousPort > 0 && GNProbeBackend(previousPort)) {
      NSLog(@"[gitnotea] 前景恢復：後端仍可用 port=%ld", previousPort);
      gitnotea_set_api_port((uint16_t)previousPort);
      GNDispatchBackendResumed();
      @synchronized (self) {
        gEnsuringBackend = NO;
      }
      return;
    }

    if (previousPort > 0) {
      NSLog(@"[gitnotea] 前景恢復：port=%ld 無回應，重新啟動後端", previousPort);
      NSError *stopError = nil;
      MobileStop(&stopError);
      if (stopError) {
        NSLog(@"[gitnotea] MobileStop（重啟前）失敗：%@", stopError);
      }
      @synchronized (self) {
        gBackendPort = 0;
      }
    } else {
      NSLog(@"[gitnotea] 前景恢復：後端尚未啟動，開始 MobileStart");
    }

    [self runMobileStartAndPublishPort:(previousPort > 0)];
    @synchronized (self) {
      gEnsuringBackend = NO;
    }
  });
}

/** 在背景佇列執行 MobileStart；reloadWebView＝因舊埠已死而重啟時要整頁重載。 */
+ (void)runMobileStartAndPublishPort:(BOOL)reloadWebView {
  NSFileManager *fm = [NSFileManager defaultManager];
  NSURL *support = [[fm URLsForDirectory:NSApplicationSupportDirectory
                               inDomains:NSUserDomainMask] firstObject];
  NSURL *documents = [[fm URLsForDirectory:NSDocumentDirectory
                                 inDomains:NSUserDomainMask] firstObject];

  // 私有資料（app.db、index.db、logs）放 Application Support；筆記庫放 Documents，
  // 配合 Info.plist 的 UIFileSharingEnabled 讓使用者可從「檔案」App 存取筆記。
  NSURL *dataURL = [support URLByAppendingPathComponent:@"GitNoteA" isDirectory:YES];
  NSURL *vaultURL = documents;
  NSError *dirError = nil;
  [fm createDirectoryAtURL:dataURL
      withIntermediateDirectories:YES
                       attributes:nil
                            error:&dirError];
  if (dirError) {
    NSLog(@"[gitnotea] 建立資料目錄失敗：%@", dirError);
  }

  @synchronized (self) {
    gBackendStarting = YES;
  }
  long port = 0;
  NSError *error = nil;
  BOOL ok = MobileStart(dataURL.path, vaultURL.path, &port, &error);
  @synchronized (self) {
    gBackendStarting = NO;
  }
  if (!ok || port <= 0) {
    NSLog(@"[gitnotea] MobileStart 失敗：%@", error ?: @"(未知錯誤)");
    return;
  }
  @synchronized (self) {
    gBackendPort = port;
  }
  NSLog(@"[gitnotea] iOS 內嵌後端啟動：port=%ld data=%@ vault=%@",
        port, dataURL.path, vaultURL.path);
  gitnotea_set_api_port((uint16_t)port);
  if (reloadWebView) {
    GNReloadWebView();
  } else {
    GNDispatchBackendResumed();
  }
}

@end

#pragma mark - System bars

extern "C" void gitnotea_ios_set_system_bars_dark(bool dark) {
  UIUserInterfaceStyle style = dark ? UIUserInterfaceStyleDark : UIUserInterfaceStyleLight;
  GNRunOnMain(^{
    for (UIScene *scene in UIApplication.sharedApplication.connectedScenes) {
      if (![scene isKindOfClass:[UIWindowScene class]]) {
        continue;
      }
      for (UIWindow *window in ((UIWindowScene *)scene).windows) {
        window.overrideUserInterfaceStyle = style;
      }
    }
  });
}

#pragma mark - Offscreen HTML renderer

@class GNHTMLRenderer;

static NSMutableSet<GNHTMLRenderer *> *gActiveRenderers = nil;

@interface GNHTMLRenderer : NSObject <WKNavigationDelegate>
@property (nonatomic, strong) WKWebView *webView;
@property (nonatomic, copy) NSString *html;
@property (nonatomic, copy) void (^completion)(WKWebView *webView, NSError *error);
@property (nonatomic, assign) BOOL finished;
@property (nonatomic, assign) BOOL waitingImages;
@property (nonatomic, assign) NSInteger pollCount;
@end

@implementation GNHTMLRenderer

- (instancetype)initWithHTML:(NSString *)html
                  completion:(void (^)(WKWebView *webView, NSError *error))completion {
  self = [super init];
  if (self) {
    _html = [html copy];
    _completion = [completion copy];
  }
  return self;
}

- (void)start {
  WKWebViewConfiguration *config = [[WKWebViewConfiguration alloc] init];
  config.websiteDataStore = [WKWebsiteDataStore defaultDataStore];
  config.defaultWebpagePreferences.allowsContentJavaScript = YES;

  // A4 寬度的離屏版面；實際列印／分頁尺寸交給 UIPrintPageRenderer 決定。
  CGRect frame = CGRectMake(0, 0, 794, 1123);
  self.webView = [[WKWebView alloc] initWithFrame:frame configuration:config];
  self.webView.navigationDelegate = self;
  self.webView.opaque = YES;
  self.webView.backgroundColor = UIColor.whiteColor;
  self.webView.scrollView.scrollEnabled = NO;

  // 保留 self 直到結束（delegate 是 weak）。
  static dispatch_once_t onceToken;
  dispatch_once(&onceToken, ^{
    gActiveRenderers = [NSMutableSet set];
  });
  [gActiveRenderers addObject:self];

  NSURL *baseURL = [NSURL URLWithString:@"http://127.0.0.1/"];
  [self.webView loadHTMLString:self.html baseURL:baseURL];

  __weak GNHTMLRenderer *weakSelf = self;
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(20 * NSEC_PER_SEC)),
                 dispatch_get_main_queue(), ^{
                   GNHTMLRenderer *strongSelf = weakSelf;
                   if (strongSelf && !strongSelf.finished) {
                     [strongSelf finishWithError:[NSError errorWithDomain:@"GitNoteA"
                                                                      code:-1
                                                                  userInfo:@{
                                                                    NSLocalizedDescriptionKey:
                                                                        @"列印頁面載入逾時"
                                                                  }]];
                   }
                 });
}

- (void)finishWithError:(NSError *)error {
  if (self.finished) {
    return;
  }
  self.finished = YES;
  [gActiveRenderers removeObject:self];
  WKWebView *webView = self.webView;
  self.webView.navigationDelegate = nil;
  void (^completion)(WKWebView *, NSError *) = self.completion;
  self.completion = nil;
  if (webView && error == nil) {
    // 讓 webView 由呼叫端的 block 強制保留（列印面板／分享面板期間需要它活著）。
    completion(webView, nil);
  } else {
    if (webView) {
      webView.navigationDelegate = nil;
    }
    completion(nil, error ?: [NSError errorWithDomain:@"GitNoteA"
                                                 code:-2
                                             userInfo:@{
                                               NSLocalizedDescriptionKey: @"列印頁面載入失敗"
                                             }]);
  }
}

- (void)waitForImagesThenFinish {
  if (self.finished || !self.webView) {
    return;
  }
  self.waitingImages = YES;
  __weak GNHTMLRenderer *weakSelf = self;
  [self.webView evaluateJavaScript:@"(function(){var imgs=document.images||[];var n=0;for(var i=0;i<imgs.length;i++){if(!imgs[i].complete)n++;}return n;})()"
                 completionHandler:^(id result, NSError *error) {
                   GNHTMLRenderer *strongSelf = weakSelf;
                   if (!strongSelf || strongSelf.finished) {
                     return;
                   }
                   NSInteger pending = [result isKindOfClass:[NSNumber class]]
                                           ? [(NSNumber *)result integerValue]
                                           : 0;
                   strongSelf.pollCount += 1;
                   if (pending <= 0 || strongSelf.pollCount >= 20) {
                     strongSelf.waitingImages = NO;
                     [strongSelf finishWithError:nil];
                     return;
                   }
                   dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(150 * NSEC_PER_MSEC)),
                                  dispatch_get_main_queue(), ^{
                                    [strongSelf waitForImagesThenFinish];
                                  });
                 }];
}

- (void)webView:(WKWebView *)webView didFinishNavigation:(WKNavigation *)navigation {
  (void)webView;
  (void)navigation;
  if (self.finished || self.waitingImages) {
    return;
  }
  // 給版面一點時間完成第一次排版，再等圖片載完。
  __weak GNHTMLRenderer *weakSelf = self;
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(120 * NSEC_PER_MSEC)),
                 dispatch_get_main_queue(), ^{
                   [weakSelf waitForImagesThenFinish];
                 });
}

- (void)webView:(WKWebView *)webView
    didFailNavigation:(WKNavigation *)navigation
            withError:(NSError *)error {
  (void)webView;
  (void)navigation;
  [self finishWithError:error];
}

- (void)webView:(WKWebView *)webView
    didFailProvisionalNavigation:(WKNavigation *)navigation
                       withError:(NSError *)error {
  (void)webView;
  (void)navigation;
  [self finishWithError:error];
}

- (void)webViewWebContentProcessDidTerminate:(WKWebView *)webView {
  (void)webView;
  [self finishWithError:[NSError errorWithDomain:@"GitNoteA"
                                            code:-3
                                        userInfo:@{
                                          NSLocalizedDescriptionKey: @"WebView 程序終止"
                                        }]];
}

@end

static void GNRenderHTML(NSString *html,
                         void (^handler)(WKWebView *webView, NSError *error)) {
  GNRunOnMain(^{
    GNHTMLRenderer *renderer = [[GNHTMLRenderer alloc] initWithHTML:html completion:handler];
    [renderer start];
  });
}

#pragma mark - Print / Share PDF

static WKWebView *gPrintWebView = nil;

extern "C" void gitnotea_ios_print_pdf(const char *html,
                                       const char *jobName,
                                       void *ctx,
                                       GNCRustCallback cb) {
  NSString *htmlString = html ? [NSString stringWithUTF8String:html] : @"";
  NSString *name = GNSafeFileName(jobName ? [NSString stringWithUTF8String:jobName] : @"", @"note");
  __block BOOL settled = NO;
  void (^finish)(NSString *) = ^(NSString *status) {
    if (settled) {
      return;
    }
    settled = YES;
    GNPostResult(status, ctx, cb);
  };

  GNRenderHTML(htmlString, ^(WKWebView *webView, NSError *error) {
    if (!webView || error) {
      NSLog(@"[gitnotea] 列印頁面載入失敗：%@", error);
      finish(@"error:print_failed");
      return;
    }
    UIPrintInteractionController *controller = [UIPrintInteractionController sharedPrintController];
    UIViewPrintFormatter *formatter = [webView viewPrintFormatter];
    if (!controller || !formatter) {
      finish(@"error:print_failed");
      return;
    }
    UIPrintInfo *info = [UIPrintInfo printInfo];
    info.jobName = name;
    info.outputType = UIPrintInfoOutputGeneral;
    controller.printInfo = info;
    controller.printFormatter = formatter;
    gPrintWebView = webView;
    void (^completion)(UIPrintInteractionController *, BOOL, NSError *) =
        ^(UIPrintInteractionController *c, BOOL completed, NSError *printError) {
          (void)c;
          (void)completed;
          // 確保列印面板存在期間 WebView 不被釋放。
          gPrintWebView = nil;
          if (printError) {
            NSLog(@"[gitnotea] 列印失敗：%@", printError);
          }
        };
    UIViewController *presenter = GNTopViewController();
    BOOL presented = NO;
    if (UIDevice.currentDevice.userInterfaceIdiom == UIUserInterfaceIdiomPad && presenter) {
      presented = [controller
          presentFromRect:CGRectMake(CGRectGetMidX(presenter.view.bounds),
                                     CGRectGetMidY(presenter.view.bounds), 0, 0)
                    inView:presenter.view
                  animated:YES
         completionHandler:completion];
    } else {
      presented = [controller presentAnimated:YES completionHandler:completion];
    }
    if (!presented) {
      gPrintWebView = nil;
      finish(@"error:print_failed");
      return;
    }
    finish(@"ok");
  });
}

static NSData *GNGeneratePDFFromWebView(WKWebView *webView, NSError **outError) {
  UIViewPrintFormatter *formatter = [webView viewPrintFormatter];
  if (!formatter) {
    if (outError) {
      *outError = [NSError errorWithDomain:@"GitNoteA"
                                      code:-10
                                  userInfo:@{NSLocalizedDescriptionKey: @"無法取得列印格式"}];
    }
    return nil;
  }
  UIPrintPageRenderer *renderer = [[UIPrintPageRenderer alloc] init];
  CGRect paperRect = CGRectMake(0, 0, 595.2, 841.8);
  CGRect printableRect = CGRectInset(paperRect, 36, 36);
  @try {
    [renderer setValue:[NSValue valueWithCGRect:paperRect] forKey:@"paperRect"];
    [renderer setValue:[NSValue valueWithCGRect:printableRect] forKey:@"printableRect"];
  } @catch (NSException *exception) {
    NSLog(@"[gitnotea] 設定 PDF 紙張尺寸失敗：%@", exception);
    if (outError) {
      *outError = [NSError errorWithDomain:@"GitNoteA"
                                      code:-11
                                  userInfo:@{NSLocalizedDescriptionKey: @"PDF 版面設定失敗"}];
    }
    return nil;
  }
  renderer.headerHeight = 0;
  renderer.footerHeight = 0;
  [renderer addPrintFormatter:formatter startingAtPageAtIndex:0];
  NSInteger pages = [renderer numberOfPages];
  if (pages <= 0) {
    if (outError) {
      *outError = [NSError errorWithDomain:@"GitNoteA"
                                      code:-12
                                  userInfo:@{NSLocalizedDescriptionKey: @"沒有可輸出的頁面"}];
    }
    return nil;
  }
  NSMutableData *data = [NSMutableData data];
  UIGraphicsBeginPDFContextToData(data, paperRect, nil);
  [renderer prepareForDrawingPages:NSMakeRange(0, (NSUInteger)pages)];
  for (NSInteger page = 0; page < pages; page += 1) {
    UIGraphicsBeginPDFPage();
    [renderer drawPageAtIndex:page inRect:paperRect];
  }
  UIGraphicsEndPDFContext();
  return [data copy];
}

static void GNConfigureActivityPopover(UIActivityViewController *activity,
                                       UIViewController *presenter);

extern "C" void gitnotea_ios_share_pdf(const char *html,
                                       const char *jobName,
                                       void *ctx,
                                       GNCRustCallback cb) {
  NSString *htmlString = html ? [NSString stringWithUTF8String:html] : @"";
  NSString *name = GNSafeFileName(jobName ? [NSString stringWithUTF8String:jobName] : @"", @"note");
  __block BOOL settled = NO;
  void (^finish)(NSString *) = ^(NSString *status) {
    if (settled) {
      return;
    }
    settled = YES;
    GNPostResult(status, ctx, cb);
  };

  GNRenderHTML(htmlString, ^(WKWebView *webView, NSError *error) {
    if (!webView || error) {
      NSLog(@"[gitnotea] 分享 PDF：頁面載入失敗：%@", error);
      finish(@"error:share_failed");
      return;
    }
    NSError *pdfError = nil;
    NSData *pdf = GNGeneratePDFFromWebView(webView, &pdfError);
    if (!pdf || pdf.length == 0) {
      NSLog(@"[gitnotea] 產生 PDF 失敗：%@", pdfError);
      finish(@"error:pdf_failed");
      return;
    }
    NSString *stem = [name stringByDeletingPathExtension];
    if (stem.length == 0) {
      stem = @"note";
    }
    NSString *fileName = [stem stringByAppendingPathExtension:@"pdf"];
    NSString *path = GNWriteTempFile(kGNShareDirName, fileName, pdf);
    if (!path) {
      finish(@"error:pdf_failed");
      return;
    }
    NSURL *fileURL = [NSURL fileURLWithPath:path];
    UIViewController *presenter = GNTopViewController();
    if (!presenter) {
      finish(@"error:share_panel");
      return;
    }
    UIActivityViewController *activity =
        [[UIActivityViewController alloc] initWithActivityItems:@[ fileURL ]
                                          applicationActivities:nil];
    activity.modalPresentationStyle = UIModalPresentationFormSheet;
    activity.completionWithItemsHandler =
        ^(UIActivityType activityType, BOOL completed, NSArray *returnedItems, NSError *activityError) {
          (void)activityType;
          (void)completed;
          (void)returnedItems;
          if (activityError) {
            NSLog(@"[gitnotea] 分享面板關閉時回報錯誤：%@", activityError);
          }
          [[NSFileManager defaultManager] removeItemAtURL:fileURL error:nil];
        };
    GNConfigureActivityPopover(activity, presenter);
    [presenter presentViewController:activity animated:YES completion:nil];
    finish(@"ok");
  });
}

#pragma mark - Open attachment (Quick Look)

/*
 * 開啟 PDF／Office 附件：用系統 Quick Look 全螢幕預覽。
 *
 * 不要再用 UIDocumentInteractionController 的 `presentOptionsMenuFromRect:`——
 * 零尺寸錨點會在 iPhone 右下角畫出一塊「像被放大裁切」的怪選單。
 * 也不要一進來就丟 UIActivityViewController：在 Tauri／WKWebView 殼層裡，
 * 分享 sheet 有時仍會以殘缺浮層出現；Quick Look 是獨立全螢幕 VC，分享改走
 * 預覽列上的系統按鈕，版面才正常。
 */
@interface GNPreviewSession : NSObject <QLPreviewControllerDataSource, QLPreviewControllerDelegate>
@property (nonatomic, strong) NSURL *fileURL;
@property (nonatomic, strong) QLPreviewController *controller;
@end

static GNPreviewSession *gPreviewSession = nil;

@implementation GNPreviewSession

- (NSInteger)numberOfPreviewItemsInPreviewController:(QLPreviewController *)controller {
  (void)controller;
  return self.fileURL ? 1 : 0;
}

- (id<QLPreviewItem>)previewController:(QLPreviewController *)controller
                    previewItemAtIndex:(NSInteger)index {
  (void)controller;
  (void)index;
  return self.fileURL;
}

- (void)previewControllerDidDismiss:(QLPreviewController *)controller {
  (void)controller;
  if (self.fileURL) {
    [[NSFileManager defaultManager] removeItemAtURL:self.fileURL error:nil];
  }
  self.fileURL = nil;
  self.controller = nil;
  if (gPreviewSession == self) {
    gPreviewSession = nil;
  }
}

@end

/** 把分享面板錨在畫面中央，避免 iPad／緊湊寬度又退化成右下角小浮窗。 */
static void GNConfigureActivityPopover(UIActivityViewController *activity,
                                       UIViewController *presenter) {
  UIPopoverPresentationController *popover = activity.popoverPresentationController;
  if (!popover || !presenter.view) {
    return;
  }
  popover.sourceView = presenter.view;
  CGRect bounds = presenter.view.bounds;
  popover.sourceRect =
      CGRectMake(CGRectGetMidX(bounds) - 0.5, CGRectGetMidY(bounds) - 0.5, 1, 1);
  popover.permittedArrowDirections = 0;
}

static void GNPresentActivityForFile(NSURL *fileURL, void (^onDone)(void)) {
  UIViewController *presenter = GNTopViewController();
  if (!presenter) {
    if (onDone) {
      onDone();
    }
    return;
  }
  UIActivityViewController *activity =
      [[UIActivityViewController alloc] initWithActivityItems:@[ fileURL ]
                                        applicationActivities:nil];
  activity.modalPresentationStyle = UIModalPresentationFormSheet;
  activity.completionWithItemsHandler =
      ^(UIActivityType activityType, BOOL completed, NSArray *returnedItems, NSError *activityError) {
        (void)activityType;
        (void)completed;
        (void)returnedItems;
        if (activityError) {
          NSLog(@"[gitnotea] 附件分享面板關閉時回報錯誤：%@", activityError);
        }
        if (onDone) {
          onDone();
        }
      };
  GNConfigureActivityPopover(activity, presenter);
  [presenter presentViewController:activity animated:YES completion:nil];
}

extern "C" void gitnotea_ios_open_attachment(const char *fileName,
                                             const char *mimeType,
                                             const char *dataBase64,
                                             void *ctx,
                                             GNCRustCallback cb) {
  NSString *rawName = fileName ? [NSString stringWithUTF8String:fileName] : @"";
  NSString *safeName = GNSafeFileName(rawName, @"attachment");
  NSString *base64 = dataBase64 ? [NSString stringWithUTF8String:dataBase64] : @"";
  (void)mimeType;
  __block BOOL settled = NO;
  void (^finish)(NSString *) = ^(NSString *status) {
    if (settled) {
      return;
    }
    settled = YES;
    GNPostResult(status, ctx, cb);
  };

  dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
    NSData *data = GNDecodeBase64(base64);
    if (!data) {
      finish(@"error:open_failed");
      return;
    }
    NSString *path = GNWriteTempFile(kGNOpenDirName, safeName, data);
    if (!path) {
      finish(@"error:open_failed");
      return;
    }
    GNRunOnMain(^{
      UIViewController *presenter = GNTopViewController();
      if (!presenter) {
        [[NSFileManager defaultManager] removeItemAtPath:path error:nil];
        finish(@"error:open_failed");
        return;
      }
      NSURL *fileURL = [NSURL fileURLWithPath:path];

      // 先收掉可能殘留的舊預覽，避免兩個 session 搶同一個暫存路徑。
      if (gPreviewSession.controller.presentingViewController) {
        [gPreviewSession.controller.presentingViewController
            dismissViewControllerAnimated:NO
                               completion:nil];
      }
      gPreviewSession = nil;

      if ([QLPreviewController canPreviewItem:fileURL]) {
        GNPreviewSession *session = [[GNPreviewSession alloc] init];
        session.fileURL = fileURL;
        QLPreviewController *preview = [[QLPreviewController alloc] init];
        preview.dataSource = session;
        preview.delegate = session;
        preview.modalPresentationStyle = UIModalPresentationFullScreen;
        session.controller = preview;
        gPreviewSession = session;
        [presenter presentViewController:preview animated:YES completion:nil];
        finish(@"ok");
        return;
      }

      // Quick Look 不認得的類型：退回分享／開啟面板（仍避免 DIC options menu）。
      GNPresentActivityForFile(fileURL, ^{
        [[NSFileManager defaultManager] removeItemAtURL:fileURL error:nil];
      });
      finish(@"ok");
    });
  });
}

#pragma mark - Save attachment (export via Files picker)

@interface GNSavePickerDelegate : NSObject <UIDocumentPickerDelegate>
@property (nonatomic, copy) void (^onResult)(NSString *status);
@end

static UIDocumentPickerViewController *gSavePicker = nil;
static GNSavePickerDelegate *gSavePickerDelegate = nil;

@implementation GNSavePickerDelegate

- (void)documentPicker:(UIDocumentPickerViewController *)controller
    didPickDocumentsAtURLs:(NSArray<NSURL *> *)urls {
  (void)controller;
  NSString *status = @"cancel";
  NSURL *destination = urls.firstObject;
  if (destination) {
    status = [@"ok:" stringByAppendingString:destination.path ?: destination.lastPathComponent];
  }
  void (^callback)(NSString *) = self.onResult;
  self.onResult = nil;
  gSavePicker = nil;
  gSavePickerDelegate = nil;
  if (callback) {
    callback(status);
  }
}

- (void)documentPickerWasCancelled:(UIDocumentPickerViewController *)controller {
  (void)controller;
  void (^callback)(NSString *) = self.onResult;
  self.onResult = nil;
  gSavePicker = nil;
  gSavePickerDelegate = nil;
  if (callback) {
    callback(@"cancel");
  }
}

@end

extern "C" void gitnotea_ios_save_file(const char *fileName,
                                       const char *mimeType,
                                       const char *dataBase64,
                                       void *ctx,
                                       GNCRustCallback cb) {
  NSString *rawName = fileName ? [NSString stringWithUTF8String:fileName] : @"";
  NSString *safeName = GNSafeFileName(rawName, @"download");
  NSString *base64 = dataBase64 ? [NSString stringWithUTF8String:dataBase64] : @"";
  (void)mimeType;
  __block BOOL settled = NO;
  void (^finish)(NSString *) = ^(NSString *status) {
    if (settled) {
      return;
    }
    settled = YES;
    GNPostResult(status, ctx, cb);
  };

  dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
    NSData *data = GNDecodeBase64(base64);
    if (!data) {
      finish(@"error:download_failed");
      return;
    }
    NSString *subdir = [NSString stringWithFormat:@"%@/%@", kGNExportDirName, NSUUID.UUID.UUIDString];
    NSString *path = GNWriteTempFile(subdir, safeName, data);
    if (!path) {
      finish(@"error:write_failed");
      return;
    }
    GNRunOnMain(^{
      UIViewController *presenter = GNTopViewController();
      if (!presenter) {
        finish(@"error:download_failed");
        return;
      }
      UIDocumentPickerViewController *picker =
          [[UIDocumentPickerViewController alloc] initForExportingURLs:@[ [NSURL fileURLWithPath:path] ]
                                                               asCopy:YES];
      GNSavePickerDelegate *delegate = [[GNSavePickerDelegate alloc] init];
      delegate.onResult = finish;
      picker.delegate = delegate;
      gSavePicker = picker;
      gSavePickerDelegate = delegate;
      [presenter presentViewController:picker animated:YES completion:nil];
    });
  });
}
