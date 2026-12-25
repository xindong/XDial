package com.xd.xdial.android;

import android.app.*;
import android.content.*;
import android.content.res.Configuration;
import android.net.*;
import android.os.*;
import java.net.NetworkInterface;
import java.net.InetAddress;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.*;
import org.json.*;
import libbox.*;

/** Android owns OS resources; the shared controller owns intent/epoch/retries. */
public final class TunnelService extends VpnService {
 public static volatile String state="未连接", probeResult="", surveyResult="";
 /** Sanitized cause of the latest failed attempt; cleared when another attempt starts. */
 static volatile String failureDetail="";
 public static volatile HomeProblem homeProblem;
 public static volatile boolean active, settingUp;
 public static volatile long selectionRevision;
 static volatile long connectedSince;
 private static volatile Libbox_ trafficSource;
 static String homeTrafficTotals(){Libbox_ source=trafficSource;return source==null?"{}":source.trafficTotals();}
 private Network connectedNetwork;
 private final TunnelNoticeSession noticeSession=new TunnelNoticeSession();
 private String observedPath="";
 private boolean endOnNetworkChange(Network next){
  if(!active||settingUp||profileImport!=null||connectedNetwork==null||connectedNetwork.equals(next)||ConnectionOptions.enabled(this,ConnectionOptions.HANDOVER))return false;
  finishProblem(HomeProblem.Kind.NETWORK,"网络已变化，自动连回已关闭");return true;
 }
 public static volatile String tailscaleStatus="", setupMessage="";
 private static volatile String setupLine="";
 static boolean ownsSetup(String line){return settingUp && line!=null && !line.isEmpty() && line.equals(setupLine);}
 private volatile OnlineProfileImport profileImport;
 private volatile Network importNetwork;
 private volatile LinkProperties importLinks;
 private Runnable importTimeout;
 private final Handler mainHandler=new Handler(Looper.getMainLooper());
 private void invalidateImport(Network network,LinkProperties value,boolean lost){
  OnlineProfileImport request=profileImport;Network captured=importNetwork;
  if(request!=null && captured!=null && ((lost&&captured.equals(network)) || (!lost&&(!captured.equals(network)||(value!=null&&!value.equals(importLinks)))))){
   request.cancelled=true;Libbox_ runtime=request.runtime;if(runtime!=null)runtime.cancelPreparation();
  }
 }
 private ScheduledFuture<?> statusRefresh, switchRefresh, retireSwitch;
 private volatile boolean switching;
 private boolean coreReady,verifying;
 private long switchToken;
 private String sessionDNS="",sessionInterfaces="",sessionInterface="";
 private int sessionInterfaceIndex;
 private VpnServerResolver sessionResolver;
 private final java.util.concurrent.atomic.AtomicLong switchRequests=new java.util.concurrent.atomic.AtomicLong();
 private final ScheduledExecutorService worker=Executors.newSingleThreadScheduledExecutor();
 private final ExecutorService readiness=Executors.newSingleThreadExecutor();
 // Rule downloads must never queue a network observation behind them.
 private final ExecutorService countryWorker=Executors.newSingleThreadExecutor();
 private final ExecutorService probes=Executors.newSingleThreadExecutor();
 private final ConnectionController lifecycle=Libbox.newConnectionController();
 private volatile Libbox_ core;
 private ParcelFileDescriptor tunnel;
 private ConnectivityManager connectivity;
 private Network underlay;
 private LinkProperties links;
 private final UnderlayAttempt<Network,LinkProperties> attemptUnderlay=new UnderlayAttempt<>();
 private NetworkCapabilities capabilities;
 private boolean watching,blocked;
 private volatile boolean destroyed,stopRequested;
 private long coreEpoch, preparationSockets;
 private ScheduledFuture<?> retry;
 private boolean screenWatching;
 private final BroadcastReceiver screenOn=new BroadcastReceiver(){
  @Override public void onReceive(Context context,Intent intent){
   if(Intent.ACTION_SCREEN_ON.equals(intent.getAction()))enqueue(TunnelService.this::wakeParkedRecovery);
  }
 };
 private void watchParkedRecovery(){
  if(screenWatching||settingUp||profileImport!=null||observedPath.isEmpty())return;
  IntentFilter filter=new IntentFilter(Intent.ACTION_SCREEN_ON);
  try{
   if(Build.VERSION.SDK_INT>=33)registerReceiver(screenOn,filter,RECEIVER_NOT_EXPORTED);
   else registerReceiver(screenOn,filter);
   screenWatching=true;
  }catch(SecurityException unavailable){
   // Network callbacks can still resume the parked connection.
   android.util.Log.w("XDialRecovery","Screen-on receiver unavailable");
  }
 }
 private void stopWatchingScreen(){
  if(!screenWatching)return;
  screenWatching=false;
  try{unregisterReceiver(screenOn);}catch(IllegalArgumentException alreadyReleased){}
 }
 private boolean recoveryEnabled(){
  return ConnectionOptions.enabled(this,connectedNetwork==null?ConnectionOptions.HANDOVER:ConnectionOptions.RETRY);
 }
 private void wakeParkedRecovery(){
  if(!screenWatching||destroyed||stopRequested||!active||settingUp||profileImport!=null)return;
  if(underlay==null||links==null||capabilities==null||blocked||observedPath.isEmpty()||!recoveryEnabled())return;
  try{
   JSONObject snapshot=new JSONObject(lifecycle.snapshot());
   if(!snapshot.getBoolean("desired")||!"waiting_network".equals(snapshot.getString("phase")))return;
  }catch(JSONException invalid){return;}
  // Screen-on is a chance to try again, not proof of gateway reachability.
  // Reuse the controller's wake transition only after backoff is exhausted.
  lifecycle.networkBecameReachable();
  reconcile();
 }
 private ScheduledFuture<?> vpnReleaseTimeout;
 private boolean waitingVpnRelease;

 private final java.util.concurrent.atomic.AtomicLong protectedSockets=new java.util.concurrent.atomic.AtomicLong();
 private final java.util.concurrent.atomic.AtomicLong protectionFailures=new java.util.concurrent.atomic.AtomicLong();
 private final java.util.concurrent.atomic.AtomicLong observedNetworkRevision=new java.util.concurrent.atomic.AtomicLong();
 static volatile String homeObservation="";
 private void clearObservation(){homeObservation="";surveyResult="";selectionRevision++;}
 private void enqueue(Runnable action) {
  if(destroyed)return;
  try {worker.execute(()->{if(!destroyed)action.run();});}catch(RejectedExecutionException ignored){}
 }
 private final ConnectivityManager.NetworkCallback networks=new ConnectivityManager.NetworkCallback() {
  @Override public void onAvailable(Network network) {attemptUnderlay.available(network);clearObservation();invalidateImport(network,null,false);observedNetworkRevision.incrementAndGet();enqueue(()->{if(!active||endOnNetworkChange(network)){return;}underlay=network;links=null;capabilities=null;blocked=false;});}
  @Override public void onCapabilitiesChanged(Network network,NetworkCapabilities value) {enqueue(()->{
   if(!network.equals(underlay))return;
   int validated=NetworkCapabilities.NET_CAPABILITY_VALIDATED;
   boolean becameValidated=capabilities!=null && !capabilities.hasCapability(validated) && value.hasCapability(validated);
   capabilities=value;observe(becameValidated);
  });}
  @Override public void onLinkPropertiesChanged(Network network,LinkProperties value) {invalidateImport(network,value,false);observedNetworkRevision.incrementAndGet();enqueue(()->{if(network.equals(underlay)){links=value;observe();}});}
  @Override public void onBlockedStatusChanged(Network network,boolean value) {if(value)invalidateImport(network,null,true);observedNetworkRevision.incrementAndGet();enqueue(()->{if(network.equals(underlay)){blocked=value;observe();}});}
  @Override public void onLost(Network network) {attemptUnderlay.lost(network);clearObservation();invalidateImport(network,null,true);observedNetworkRevision.incrementAndGet();enqueue(()->{if(network.equals(underlay)){if(endOnNetworkChange(null)){return;}underlay=null;links=null;capabilities=null;updatePath("",false);}});}
 };
 private final ConnectivityManager.NetworkCallback defaultNetwork=new ConnectivityManager.NetworkCallback(){
  @Override public void onAvailable(Network network){enqueue(TunnelService.this::acquireSystemNetwork);}
  @Override public void onCapabilitiesChanged(Network network,NetworkCapabilities value){enqueue(TunnelService.this::acquireSystemNetwork);}
  @Override public void onLost(Network network){enqueue(TunnelService.this::acquireSystemNetwork);}
 };
 private ScheduledFuture<?> surveyTick;
 private String candidateKey,candidateSSID,candidateCountry;
 private long candidateMode;
 private final CountryObservation region=Libbox.newCountryObservation();
 private Libbox_ countryProbe;
 @Override public void onCreate(){super.onCreate();connectivity=getSystemService(ConnectivityManager.class);}
 @Override public int onStartCommand(Intent intent,int flags,int id) {
  String action=intent==null?"":intent.getAction();
  if("cancel-import".equals(action)){
   String requestID=intent.getStringExtra("request");OnlineProfileImport current=profileImport;
   if(current!=null&&current.id.equals(requestID)){cancelPreparation();enqueue(()->{state="未连接";finish();});}
   else if(!active)stopSelf();return START_NOT_STICKY;
  }
  final OnlineProfileImport incoming="import-profile".equals(action)?OnlineProfileImport.find(intent.getStringExtra("request")):null;
  if("import-profile".equals(action)&&(incoming==null||incoming.cancelled||active)){if(incoming!=null)incoming.complete();if(!active)stopSelf();return START_NOT_STICKY;}
  if("stop".equals(action)){noticeSession.end();cancelPreparation();enqueue(()->{homeProblem=null;state="未连接";finish();});return START_NOT_STICKY;}
  if("switch-scenario".equals(action)){
   final String target=intent.getStringExtra("scenario");final long request=switchRequests.incrementAndGet();
   Libbox_ current=core;if(switching&&current!=null)current.cancelPreparation();
   enqueue(()->switchScenario(request,target));return START_NOT_STICKY;
  }
  final String requestedLine=intent==null?null:intent.getStringExtra("line");
  if("tailscale-end".equals(action)){enqueue(()->{if(ownsSetup(requestedLine)){state="未连接";finish();}});return START_NOT_STICKY;}
  if("tailscale-login".equals(action)){enqueue(()->{
   if(core==null||!ownsSetup(requestedLine))return;
   try{tailscaleStatus=core.beginTailscaleLogin("tailscale-"+setupLine);setupMessage="请打开浏览器完成登录";}
   catch(Exception error){setupMessage="暂未取得登录地址，请检查网络后重试";}
  });return START_NOT_STICKY;}
  if("tailscale-logout".equals(action)){enqueue(()->{
   if(core==null||!ownsSetup(requestedLine))return;
   try{core.tailscaleLogout("tailscale-"+setupLine);TailscaleSignIn.record(this,setupLine,false);tailscaleStatus="";setupMessage="已退出登录";}
   catch(Exception error){setupMessage="退出登录未完成，请检查网络后重试";}
  });return START_NOT_STICKY;}
  if("tailscale-select".equals(action)){final String node=intent.getStringExtra("node");enqueue(()->{
   if(core==null||!ownsSetup(requestedLine))return;
   try{
    String fresh=core.tailscaleStatus("tailscale-"+setupLine);
    ProfileStore store=new ProfileStore(this);
    String updated=TailscaleExit.save(store.load(),setupLine,fresh,node);
    // Retire the setup identity owner before publishing a data-session binding.
    TailscaleSignIn.record(this,setupLine,true);
    stopCore();store.save(updated);MobileSelection.invalidate();state="Tailscale 出口节点已保存";finish();
   }catch(Exception error){setupMessage="节点暂不可用或无法保存，请刷新后重试";if(core==null){state="无法保存场景，原配置保留";finish();}}
  });return START_NOT_STICKY;}
  if("probe".equals(action)){
   enqueue(()->{if(core!=null){final long epoch=coreEpoch;probes.execute(()->{
    String result=ConnectionProbe.run(connectivity);
    enqueue(()->{if(core!=null && coreEpoch==epoch){probeResult=result;android.util.Log.i("XDialProbe",result);}});
   });}});return START_NOT_STICKY;
  }
  if("identity-test".equals(action)){
   if((getApplicationInfo().flags&android.content.pm.ApplicationInfo.FLAG_DEBUGGABLE)!=0)enqueue(()->{
    try{probeResult=IdentityStore.verify(this)+"\n"+ProfileStore.verify(this);}catch(Exception error){probeResult="安全存储验收失败";}
    android.util.Log.i("XDialProbe",probeResult);
   });return START_NOT_STICKY;
  }
  if("diagnose".equals(action)){enqueue(this::diagnose);return START_NOT_STICKY;}
  if(!active)stopRequested=false;
  beginNotification();
  enqueue(()->{
   if(active){if(incoming!=null)incoming.complete();return;}
   if(incoming!=null&&incoming.cancelled){incoming.complete();finish();return;}
   homeProblem=null;profileImport=incoming;
   noticeSession.begin();
   if(stopRequested){state="未连接";finish();return;}
   settingUp="tailscale-setup".equals(action);setupLine=settingUp?intent.getStringExtra("line"):"";tailscaleStatus="";setupMessage="";
   synchronized(ProfileStore.class){active=true;}probeResult="";surveyResult="";failureDetail="";lifecycle.requestConnection(true);state="等待可用网络";showNotice(Notice.WAITING);
   if(profileImport!=null){importTimeout=()->{if(profileImport!=null){cancelPreparation();enqueue(()->{state="配置下载超时";finish();});}};mainHandler.postDelayed(importTimeout,35000);}
   surveyTick=worker.scheduleWithFixedDelay(this::surveySession,0,5,TimeUnit.SECONDS);
   acquireSystemNetwork();
  });
  return START_NOT_STICKY;
 }
 private enum Notice {
  STARTING("正在启动"), WAITING("等待可用网络"), PARKED("等待重连"), RELEASE("等待系统释放 VPN"), CONNECTING("正在连接"),
  VERIFYING("正在验证连接"), RETRYING("正在重试"), SETUP("账号设置 · 未接管流量"),
  IMPORTING("配置导入 · 未接管流量"), CONNECTED("已连接"), STOPPING("正在结束连接");
  final String label;
  Notice(String label){this.label=label;}
 }
 private Notice displayedNotice;
 private static final java.util.ArrayDeque<String> timeline=new java.util.ArrayDeque<>();
 private static synchronized void event(String label){if(timeline.size()==20){timeline.removeFirst();}String time=new java.text.SimpleDateFormat("HH:mm:ss",java.util.Locale.ROOT).format(new java.util.Date());timeline.addLast(time+"  "+label);}
 static synchronized String recentEvents(){return timeline.isEmpty()?"暂无记录":String.join("\n",timeline);}
 static synchronized String recentEvents(Context context){return ServiceText.display(context,recentEvents());}
 private synchronized void beginNotification(){
  if(displayedNotice!=null)return;
  getSystemService(NotificationManager.class).createNotificationChannel(new NotificationChannel("connection",ServiceText.display(this,"连接状态"),NotificationManager.IMPORTANCE_LOW));
  startForeground(1,notification(Notice.STARTING));displayedNotice=Notice.STARTING;event(Notice.STARTING.label);
 }
 private synchronized void showNotice(Notice notice){
  if(displayedNotice==null||displayedNotice==Notice.STOPPING||destroyed||(stopRequested&&notice!=Notice.STOPPING)||displayedNotice==notice)return;
  getSystemService(NotificationManager.class).notify(1,notification(notice));displayedNotice=notice;event(notice.label);
 }
 private synchronized void removeNotification(){displayedNotice=null;stopForeground(STOP_FOREGROUND_REMOVE);}
 private Notification notification(Notice notice){
  PendingIntent open=PendingIntent.getActivity(this,0,new Intent(this,MainActivity.class),PendingIntent.FLAG_IMMUTABLE);
  PendingIntent stop=PendingIntent.getService(this,1,new Intent(this,TunnelService.class).setAction("stop"),PendingIntent.FLAG_IMMUTABLE);
  Notification.Builder builder=new Notification.Builder(this,"connection").setSmallIcon(android.R.drawable.stat_sys_upload_done)
   .setContentTitle("XDial").setContentText(ServiceText.display(this,notice.label)).setContentIntent(open).setOngoing(true).setOnlyAlertOnce(true)
   .setShowWhen(notice==Notice.CONNECTED).addAction(new Notification.Action.Builder(null,ServiceText.display(this,"断开"),stop).build());
  if(notice==Notice.CONNECTED)builder.setWhen(System.currentTimeMillis()-(SystemClock.elapsedRealtime()-connectedSince)).setUsesChronometer(true);
  return builder.build();
 }
 private void acquireSystemNetwork(){
  if(destroyed||!active||stopRequested||watching)return;
  try {
    Network current=connectivity.getActiveNetwork();NetworkCapabilities caps=current==null?null:connectivity.getNetworkCapabilities(current);
    if(caps!=null && caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN)){
     // Closing our last fd and Android withdrawing its VPN Network are separate
     // events. Never bypass a still-visible VPN or rank interfaces to get out.
     if(!waitingVpnRelease){
      logTunnelOwnership("waiting-vpn-release");state="等待系统释放 VPN";showNotice(Notice.RELEASE);
      connectivity.registerDefaultNetworkCallback(defaultNetwork);waitingVpnRelease=true;
      vpnReleaseTimeout=worker.schedule(()->{if(waitingVpnRelease){finishProblem(HomeProblem.Kind.VPN,"系统仍有 VPN 连接，请先断开后重试");}},20,TimeUnit.SECONDS);
     }
     return;
    }
    stopWaitingForVpnRelease();
    // Android selects its best matching network. No interface/transport ranking.
    connectivity.requestNetwork(new NetworkRequest.Builder().addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
     .addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN).build(),networks);
    watching=true;
  }catch(Exception error){finishProblem(HomeProblem.Kind.NETWORK,"无法取得系统网络，请检查 VPN 状态");}
 }
 private void stopWaitingForVpnRelease(){
  if(vpnReleaseTimeout!=null){vpnReleaseTimeout.cancel(false);vpnReleaseTimeout=null;}
  if(waitingVpnRelease){try{connectivity.unregisterNetworkCallback(defaultNetwork);}catch(Exception ignored){}waitingVpnRelease=false;}
 }
 private void observe(){observe(false);}
 private void observe(boolean becameValidated){
  if(underlay==null || links==null || capabilities==null)return;
  boolean usable=!blocked && links.getInterfaceName()!=null && !links.getLinkAddresses().isEmpty() && !links.getDnsServers().isEmpty()
   && capabilities.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET) && !capabilities.hasTransport(NetworkCapabilities.TRANSPORT_VPN);
  // Keep only stable network facts. LinkProperties.toString() also includes
  // mutable transport tuning such as TCP buffers, which must not force a
  // connection rebuild during an otherwise unchanged mobile-network handover.
  updatePath(usable?networkFingerprint():"",becameValidated);
 }
 private String networkFingerprint(){
  List<String> addresses=new ArrayList<>();
  for(LinkAddress address:links.getLinkAddresses()){
   InetAddress value=address.getAddress();
   addresses.add(value.getHostAddress()+"/"+address.getPrefixLength());
  }
  List<String> dns=new ArrayList<>();
  for(InetAddress server:links.getDnsServers())dns.add(server.getHostAddress());
  List<String> routes=new ArrayList<>();
  for(RouteInfo route:links.getRoutes()){
   String destination=route.getDestination()==null?"":route.getDestination().toString();
   String gateway=route.getGateway()==null?"":route.getGateway().getHostAddress();
   String iface=route.getInterface()==null?"":route.getInterface();
   routes.add(destination+" via "+gateway+" dev "+iface);
  }
  return NetworkFingerprint.from(underlay.getNetworkHandle(),links.getInterfaceName(),addresses,dns,routes);
 }
 private void updatePath(String path,boolean becameValidated){
  if(stopRequested||destroyed||!active)return;
  if(path.isEmpty()&&!observedPath.isEmpty()&&coreEpoch!=0&&connectedNetwork==null&&!settingUp&&profileImport==null&&!ConnectionOptions.enabled(this,ConnectionOptions.HANDOVER)){finishProblem(HomeProblem.Kind.NETWORK,"首次连接时网络已断开");return;}
  if(path.isEmpty())wifiName.clear();
  observedPath=path;lifecycle.observeUnderlay(path);
  if(becameValidated)lifecycle.networkBecameReachable();
  reconcile();
 }
 private void showWaiting(){
  probeResult="";
  if(observedPath.isEmpty()){
   stopWatchingScreen();
   state="网络已断开，等待恢复";showNotice(Notice.WAITING);setUnderlyingNetworks(new Network[0]);
  }else{
   watchParkedRecovery();
   state="等待重连";showNotice(Notice.PARKED);
  }
 }
 private void reconcile(){
  if(destroyed || stopRequested || !active)return;
  try {
   JSONObject snapshot=new JSONObject(lifecycle.snapshot());long epoch=snapshot.getLong("epoch");
   if(core!=null && coreEpoch!=epoch)stopCore();
   String phase=snapshot.getString("phase");
   if(phase.equals("waiting_network")){showWaiting();return;}
   if(phase.equals("failed")){finishProblem(HomeProblem.Kind.SESSION,"连接尝试已结束");return;}
   long attempt=lifecycle.nextAttempt(SystemClock.elapsedRealtime());
   if(attempt!=0)connect(attempt);
  }catch(Exception error){finishProblem(HomeProblem.Kind.SESSION,"连接状态异常，请重新连接");}
 }
 private final WifiNameObservation wifiName=new WifiNameObservation();
 private String currentSSID(){
  if(underlay==null||links==null||capabilities==null||!capabilities.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)
    ||checkSelfPermission(android.Manifest.permission.ACCESS_FINE_LOCATION)!=android.content.pm.PackageManager.PERMISSION_GRANTED){
   wifiName.clear();return "";
  }
  try{
   boolean locationEnabled=Build.VERSION.SDK_INT>=28
    ?getSystemService(android.location.LocationManager.class).isLocationEnabled()
    :android.provider.Settings.Secure.getInt(getContentResolver(),android.provider.Settings.Secure.LOCATION_MODE,0)!=0;
   if(!locationEnabled){wifiName.clear();return "";}
   android.net.wifi.WifiManager wifi=(android.net.wifi.WifiManager)getApplicationContext().getSystemService(WIFI_SERVICE);
   android.net.wifi.WifiInfo info=wifi==null?null:wifi.getConnectionInfo();
   String ssid=info==null?null:info.getSSID();
   if(ssid==null||android.net.wifi.WifiManager.UNKNOWN_SSID.equals(ssid))ssid="";
   if(ssid.length()>=2&&ssid.startsWith("\"")&&ssid.endsWith("\""))ssid=ssid.substring(1,ssid.length()-1);
   return wifiName.observe(underlay.getNetworkHandle(),surveyPath(),ssid,SystemClock.elapsedRealtime());
  }catch(SecurityException unavailable){wifiName.clear();return "";}
 }
 // Link updates such as DNS refreshes do not constitute a different network
 // for the bounce guard. Go combines these physical facts with the SSID.
 private String surveyPath(){
  java.util.TreeSet<String> gateways=new java.util.TreeSet<>();
  for(RouteInfo route:links.getRoutes()){
   if(route.isDefaultRoute()&&route.getGateway()!=null)gateways.add(route.getGateway().getHostAddress());
  }
  return links.getInterfaceName()+":"+gateways;
 }
 private java.util.concurrent.atomic.AtomicBoolean protectionDenied;
 private void bindProtector(Libbox_ runtime,Network captured)throws Exception{
   // Keep a late callback from a retired runtime or country probe isolated.
   java.util.concurrent.atomic.AtomicBoolean denied=new java.util.concurrent.atomic.AtomicBoolean();
   if(runtime==core)protectionDenied=denied;
   runtime.setSocketProtector(fd->{
    try{
     if(!protect((int)fd))throw new SecurityException("Socket protection denied");
     try(ParcelFileDescriptor duplicate=ParcelFileDescriptor.fromFd((int)fd)){captured.bindSocket(duplicate.getFileDescriptor());}
     protectedSockets.incrementAndGet();
    }catch(Exception error){
     if(error instanceof SecurityException){
      denied.set(true);
     }
     protectionFailures.incrementAndGet();
     throw error;
    }
   });
 }
 private void connect(final long epoch){
  stopWatchingScreen();
  protectionDenied=null;
  state="正在连接";probeResult="";failureDetail="";coreEpoch=epoch;showNotice(profileImport!=null?Notice.IMPORTING:settingUp?Notice.SETUP:Notice.CONNECTING);
  String stage="配置读取";HomeProblem.Kind kind=HomeProblem.Kind.PROFILE;
  try {

   String ssid=currentSSID();
   String profile=profileImport==null?new ProfileStore(this).load():Libbox.profileLibraryRuntime(profileImport.library);
   kind=HomeProblem.Kind.NETWORK;stage="系统网络";
   final Network captured=underlay;
   if(captured==null || links==null || capabilities==null)throw new java.net.SocketException("Underlay unavailable");
   NetworkInterface nic=NetworkInterface.getByName(links.getInterfaceName());
   if(nic==null)throw new java.net.SocketException("Interface unavailable");
   attemptUnderlay.begin(captured,links);
   kind=HomeProblem.Kind.PROFILE;stage="配置编译";
   JSONArray systemDNS = new JSONArray();
   for(java.net.InetAddress server : links.getDnsServers()) systemDNS.put(UnderlayDNS.address(server,nic.getIndex()));
   kind=HomeProblem.Kind.SESSION;stage="核心初始化";
   String clientVersion="";
   try{
    android.content.pm.PackageInfo info=android.os.Build.VERSION.SDK_INT>=33
     ?getPackageManager().getPackageInfo(getPackageName(),android.content.pm.PackageManager.PackageInfoFlags.of(0))
     :getPackageManager().getPackageInfo(getPackageName(),0);
    if(info.versionName!=null)clientVersion=info.versionName;
   }catch(Exception ignored){}
   Configuration resources=getResources().getConfiguration();
   String deviceType=resources.smallestScreenWidthDp>=600?"tablet":"phone";
   if((resources.uiMode & Configuration.UI_MODE_TYPE_MASK)==Configuration.UI_MODE_TYPE_TELEVISION)deviceType="tv";
   Libbox.setClientIdentity(clientVersion,"Android",Build.VERSION.RELEASE,deviceType);
   core=Libbox.new_(new Callback(){
    public void onStatusChanged(String json){}
    public void onError(long code,String message){enqueue(()->{
     if(core==null || !active || coreEpoch!=epoch)return;
     boolean retryable=lifecycle.recordEngineError(epoch,code,!settingUp&&profileImport==null,SystemClock.elapsedRealtime());
     HomeProblem.Kind cause=code==Libbox.ErrCodeTransientNetwork||code==Libbox.ErrCodeNetwork?HomeProblem.Kind.NETWORK:
      code==Libbox.ErrCodeConfig?HomeProblem.Kind.PROFILE:HomeProblem.Kind.SESSION;
     attemptFailed(epoch,cause,retryable,"连接错误（"+code+"）",Libbox.describeFailure(message));
    });}
   });
   core.setSecureStateStore(new IdentityStore(this));
   core.setStablePacketIngress(!settingUp);
   bindProtector(core,captured);
   JSONArray snapshots = new JSONArray();
   JSONObject facts = new JSONObject();
   facts.put("mtu", nic.getMTU());
   int interfaceFlags = (nic.isUp()?1:0) | (nic.isLoopback()?4:0) | (nic.isPointToPoint()?8:0) | (nic.supportsMulticast()?16:0);
   facts.put("flags", interfaceFlags);
   JSONArray prefixes = new JSONArray();
   for(LinkAddress address : links.getLinkAddresses()) prefixes.put(address.getAddress().getHostAddress().split("%")[0]+"/"+address.getPrefixLength());
   facts.put("addresses", prefixes);
   JSONObject snapshot = new JSONObject();
   snapshot.put("name", nic.getName()); snapshot.put("index", nic.getIndex());
   snapshot.put("type", capabilities.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)?"wifi":capabilities.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR)?"cellular":"other");
   snapshot.put("facts", facts); snapshots.put(snapshot);
   core.setNetworkInterfaces(snapshots.toString());
   core.setDefaultInterface(nic.getName(),nic.getIndex());
   if(profileImport!=null){
    OnlineProfileImport request=profileImport;importNetwork=captured;importLinks=links;request.runtime=core;
    if(request.cancelled||stopRequested)throw new java.io.InterruptedIOException("Import cancelled");
    stage="下载配置来源";state="正在下载配置（未接管流量）";long before=protectedSockets.get();
    String preview=core.fetchAndroidProfilePreview(request.library,request.url,request.line,request.name,request.source,systemDNS.toString(),getNoBackupFilesDir().getAbsolutePath());
    if(request.cancelled||stopRequested||!importLinks.equals(connectivity.getLinkProperties(captured)))throw new java.io.InterruptedIOException("Import network changed");
    request.result=preview;android.util.Log.i("XDialSourceImport","prepared=true protected="+(protectedSockets.get()-before)+" failures="+protectionFailures.get());
    state="未连接";finish();return;
   }
   if(!settingUp){
    kind=HomeProblem.Kind.NETWORK;
    final long observationRevision=observedNetworkRevision.get();
    MobileSelection selection=MobileSelection.get(this);long mode=selection.modeRevision(),survey=selection.beginSurvey();String country="";
    homeObservation="checking";selectionRevision++;
    String key=selection.surveyKey(ssid);boolean queried=selection.needsCountry(key);long beforeSurvey=protectedSockets.get();
    if(queried){
     stage="观察网络地区";state="正在判断网络地区";
     region.select(captured.getNetworkHandle(),surveyPath(),ssid,mode);
     // Spend the retry before account checks or rule downloads can block
     // the previous scenario. A successful first lookup leaves one recheck.
     while(region.needsProbe()&&!stopRequested){
      String result=lookupCountry(core,systemDNS.toString());
      if(mode!=selection.modeRevision()||observationRevision!=observedNetworkRevision.get()||!ssid.equals(currentSSID()))break;
      region.record(result);
     }
     country=region.country();
    }
    if(stopRequested)throw new java.io.InterruptedIOException("Stopped");
    // Callbacks queue behind preparation: read current OS facts before using an
    // observation, so a result from a departed network cannot select a scene.
    if(observationRevision!=observedNetworkRevision.get()||!links.equals(connectivity.getLinkProperties(captured)))throw new java.net.SocketException("Underlay changed during survey");
    kind=HomeProblem.Kind.PROFILE;stage="选择场景";
    String latestSSID=currentSSID();
    if(!ssid.equals(latestSSID)){
     key=selection.surveyKey(latestSSID);
     if(selection.needsCountry(key))throw new java.net.SocketException("Wi-Fi changed during survey");
     ssid=latestSSID;country="";queried=false;
    }
    selection.observeBeforeConnect(survey,key,country);
    profile=new ProfileStore(this).load();
    JSONObject runtime=new JSONObject(profile);
    JSONObject selected=HomeCard.byId(runtime.optJSONArray("scenarios"),runtime.optString("active_scenario_id"));
    if(!VpnAccounts.forScenario(profile,runtime.optString("active_scenario_id")).optString("required").isEmpty()){
     finishProblem(HomeProblem.Kind.PROFILE,"请先登录当前场景的 VPN 账号");return;
    }
    if(selected.has("id")&&selected.optString("default_line_id").isEmpty()){
     finishProblem(HomeProblem.Kind.PROFILE,"请先为此场景选择默认出口");return;
    }
    surveyResult="";
    if(queried&&mode==selection.modeRevision())publishCountry();
    homeObservation=selection.observation(key,country);
    if(observationRevision!=observedNetworkRevision.get()){clearObservation();}else selectionRevision++;
    android.util.Log.i("XDialSurvey","queried="+queried+" found="+!country.isEmpty()+" protected="+(protectedSockets.get()-beforeSurvey));
    state="正在连接";
   }
   kind=HomeProblem.Kind.PROFILE;stage="准备离线规则";
   long beforePreparation=protectedSockets.get();
   String config;
   if(settingUp){
    config=Libbox.generateAndroidTailscaleSetupConfig(profile,setupLine,systemDNS.toString(),getNoBackupFilesDir().getAbsolutePath());
   }else{
    sessionResolver=new VpnServerResolver(captured);
    CompanySeed.seedRules(this,profile);
    StartupResult prepared=core.prepareAndroidConfigResult(profile,systemDNS.toString(),getNoBackupFilesDir().getAbsolutePath(),sessionResolver);
    if(!prepared.getMessage().isEmpty()){attemptFailed(epoch,HomeProblem.Kind.PROFILE,prepared.getRetryable(),prepared.getRetryOnNetworkChange(),"准备配置失败",prepared.getDetail());return;}
    config=prepared.getValue();
   }
   preparationSockets=protectedSockets.get()-beforePreparation;
   if(stopRequested)throw new java.io.InterruptedIOException("Stopped");
   if(settingUp){
    stage="准备 Tailscale 登录";core.startStandalone(config);
    lifecycle.completeAttempt(epoch,true,false,SystemClock.elapsedRealtime());state="Tailscale 账号设置（未接管流量）";
    refreshTailscale(epoch);return;
   }
   JSONObject generated=new JSONObject(config);
   JSONArray inbounds=generated.getJSONArray("inbounds"); JSONObject tun=null;
   for(int i=0;i<inbounds.length();i++) if(inbounds.getJSONObject(i).getString("type").equals("tun")) tun=inbounds.getJSONObject(i);
   if(tun==null) throw new IllegalStateException("No TUN");
   Builder builder=new Builder().setSession("XDial").setMtu(tun.getInt("mtu"));
   JSONArray addresses=tun.getJSONArray("address");
   for(int i=0;i<addresses.length();i++) { String[] cidr=addresses.getString(i).split("/"); builder.addAddress(cidr[0],Integer.parseInt(cidr[1])); }
   builder.addRoute("0.0.0.0",0).addRoute("::",0).addDnsServer("198.18.0.2");
   builder.setUnderlyingNetworks(new Network[]{captured});
   kind=HomeProblem.Kind.VPN;stage="建立 TUN";
   // Keep the OS TUN across unavailable-network intervals. Stop its sole reader
   // before starting the next core; never run two gVisor stacks on the same fd.
   if(tunnel==null)tunnel=builder.establish();
   if(tunnel==null)throw new IllegalStateException("VPN permission revoked");
   setUnderlyingNetworks(new Network[]{captured});core.setTunFD(tunnel.getFd());
   sessionDNS=systemDNS.toString();sessionInterfaces=snapshots.toString();sessionInterface=nic.getName();sessionInterfaceIndex=nic.getIndex();
   kind=HomeProblem.Kind.SESSION;stage="启动数据面";
   StartupResult started=core.startAndroidSessionResult(profile,config,sessionResolver);
   if(!started.getMessage().isEmpty()){
    attemptFailed(epoch,HomeProblem.Kind.SESSION,started.getRetryable(),started.getRetryOnNetworkChange(),"启动数据面失败",started.getDetail());return;
   }
   logTunnelOwnership("connected-ingress");
   if(stopRequested){state="未连接";finish();return;}
   verifying=true;
   enqueue(this::surveySession);
   awaitReady(epoch,profile,systemDNS.toString(),SystemClock.elapsedRealtime()+30000);
  }catch(Exception error){
   if(profileImport!=null){state="配置下载未完成，原配置保留";finish();return;}
   boolean transientCause=error instanceof java.net.SocketException||error instanceof java.net.SocketTimeoutException;
   boolean retryOnChange=!transientCause&&kind==HomeProblem.Kind.NETWORK
    &&error instanceof java.io.IOException&&!(error instanceof java.io.InterruptedIOException);
   attemptFailed(epoch,kind,transientCause,retryOnChange,stage+"失败（"+error.getClass().getSimpleName()+"）",describe(error));
  }
 }
 private void attemptFailed(long epoch,HomeProblem.Kind kind,boolean retryable,String message,String detail){
  attemptFailed(epoch,kind,retryable,false,message,detail);
 }
 private void attemptFailed(long epoch,HomeProblem.Kind kind,boolean transientCause,boolean retryOnChange,String message,String detail){
  String headline=FailureReason.headline(detail);if(!headline.isEmpty())message=headline;
  failureDetail=detail;
  // Network callbacks queue behind this worker, so read the OS's current view:
  // a failure racing the loss of the attempt's network must not end the intent.
  Network attempted=attemptUnderlay.network();
  boolean denied=protectionDenied!=null&&protectionDenied.get();
  boolean moved=false;
  if(retryOnChange&&!denied&&!stopRequested&&attempted!=null){
   try{moved=attemptUnderlay.changed(connectivity.getLinkProperties(attempted));}
   catch(SecurityException unavailable){denied=true;}
  }
  if(moved)android.util.Log.i("XDialLifecycle","phase=attempt-failed underlay_changed=true");
  boolean retryable=UnderlayAttempt.retryable(stopRequested,denied,transientCause,retryOnChange,moved);
  stopCore();
  if(stopRequested){state="未连接";finish();return;}
  recordFailure(message,detail);
  if(retryable&&!settingUp&&profileImport==null){
   if(!recoveryEnabled()){
    finishProblem(kind,connectedNetwork==null?message:message+" · 自动重试已关闭",detail);return;
   }
   if(connectedNetwork==null&&tunnel!=null){try{tunnel.close();}catch(java.io.IOException ignored){}tunnel=null;}
  }
  lifecycle.completeAttempt(epoch,false,retryable,SystemClock.elapsedRealtime());
  try{
   JSONObject result=new JSONObject(lifecycle.snapshot());
   String phase=result.getString("phase");
   if(phase.equals("backoff")){
    state="网络暂不可用，正在重试";showNotice(Notice.RETRYING);
    if(retry!=null)retry.cancel(false);
    retry=worker.schedule(this::reconcile,Math.max(1,result.getLong("retry_at_ms")-SystemClock.elapsedRealtime()),TimeUnit.MILLISECONDS);
   }else if(phase.equals("waiting_network")){
    showWaiting();
   }else{finishProblem(kind,message,detail);}
  }catch(JSONException invalid){finishProblem(kind,message,detail);}
 }
 private void refreshTailscale(long epoch){
  if(core==null||!settingUp||coreEpoch!=epoch)return;
  try{tailscaleStatus=core.tailscaleStatus("tailscale-"+setupLine);if(TailscaleSignIn.running(tailscaleStatus))TailscaleSignIn.record(this,setupLine,true);}
  catch(Exception error){tailscaleStatus="";setupMessage="暂时无法读取账号状态";}
  statusRefresh=worker.schedule(()->refreshTailscale(epoch),2000,TimeUnit.MILLISECONDS);
 }
 // Keep the lifecycle worker free to cancel a probe on Stop or Underlay change.
 private interface ReadyResult { void accept(boolean ready,Exception error); }
 private void checkLines(String profile,long deadline,boolean prepared,ReadyResult result){
  Libbox_ owner=core;long token=switchToken;
  readiness.execute(()->{
   boolean ready=false;Exception error=null;
   try{
    long remaining=deadline-SystemClock.elapsedRealtime();
    if(remaining>0)ready=prepared?owner.androidPreparedSwitchReady(profile,remaining):owner.androidSessionReady(profile,remaining);
   }catch(Exception failure){error=failure;}
   boolean verified=ready;Exception failure=error;
   enqueue(()->{
    if(core!=owner||stopRequested||!active||(prepared&&(!switching||token!=switchToken)))return;
    result.accept(verified&&SystemClock.elapsedRealtime()<deadline,failure);
   });
  });
 }
 private void awaitReady(long epoch,String profile,String systemDNS,long deadline){
  if(core==null||coreEpoch!=epoch||!active)return;
  if(stopRequested){state="未连接";finish();return;}
  long revision=observedNetworkRevision.get();
  state="正在验证出口连接";showNotice(Notice.VERIFYING);
  checkLines(profile,deadline,false,(ready,failure)->{
   if(coreEpoch!=epoch)return;
   try{
    if(revision!=observedNetworkRevision.get()||underlay==null||links==null||!links.equals(connectivity.getLinkProperties(underlay))){
     if(SystemClock.elapsedRealtime()>=deadline){attemptFailed(epoch,HomeProblem.Kind.NETWORK,true,"网络已变化","");return;}
     statusRefresh=worker.schedule(()->awaitReady(epoch,profile,systemDNS,deadline),500,TimeUnit.MILLISECONDS);return;
    }
    if(failure!=null)throw failure;
    if(ready){
     protectionDenied=null; // Later traffic cannot change the completed startup decision.
     verifying=false;coreReady=true;MobileSelection.get(this).connected(true);lifecycle.completeAttempt(epoch,true,false,SystemClock.elapsedRealtime());connectedNetwork=underlay;trafficSource=core;connectedSince=SystemClock.elapsedRealtime();state="已连接";showNotice(Notice.CONNECTED);
     runningScenario(new JSONObject(profile),false);
     // The preflight result may have gone stale while lines were starting.
     region.ready();
     enqueue(this::surveySession);
     Libbox_ committed=core;String base=getNoBackupFilesDir().getAbsolutePath();
     probes.execute(()->{try{android.util.Log.i("XDialRuleRefresh",committed.refreshAndroidRuleSets(profile,systemDNS,base));}catch(Exception ignored){/* Valid cache and traffic remain usable. */}});
     return;
    }
    if(SystemClock.elapsedRealtime()>=deadline){attemptFailed(epoch,HomeProblem.Kind.EXIT,true,"出口连接超时","");return;}
    statusRefresh=worker.schedule(()->awaitReady(epoch,profile,systemDNS,deadline),1000,TimeUnit.MILLISECONDS);
   }catch(Exception error){
    String reason="出口未就绪，请检查线路配置和授权",detail=describe(error);
    recordFailure(reason,detail);finishProblem(HomeProblem.Kind.EXIT,reason,detail);
   }
  });
 }
 private void publishObservation(String value){if(!value.equals(homeObservation)){homeObservation=value;selectionRevision++;}}
 private void runningScenario(JSONObject profile,boolean liveSwitch){
  String id=profile.optString("active_scenario_id");
  if(liveSwitch?noticeSession.switched(id):noticeSession.ready(id)){
   ConnectionAlerts.scenario(this,HomeCard.byId(profile.optJSONArray("scenarios"),id).optString("name"));
  }
 }
 private boolean candidateCurrent(MobileSelection selection)throws Exception{
  return candidateKey==null||(selection.modeRevision()==candidateMode&&selection.snapshot().getBoolean("automatic")
   &&candidateSSID.equals(currentSSID())&&candidateKey.equals(selection.surveyKey(candidateSSID))
   &&links!=null&&links.equals(connectivity.getLinkProperties(underlay)));
 }
 private void surveySession(){
  try{
   boolean traffic=active&&!destroyed&&!stopRequested&&!settingUp&&profileImport==null;
   if(!traffic)return;
   MobileSelection selection=MobileSelection.get(this);
   boolean automatic=selection.snapshot().getBoolean("automatic");
   if(!automatic){
    surveyResult="";cancelCountryProbe();region.clear();
    publishObservation("");return;
   }
   if((!coreReady&&!verifying)||switching||blocked||underlay==null||links==null)return;
   long revision=observedNetworkRevision.get(),request=switchRequests.get(),mode=selection.modeRevision();
   String ssid=currentSSID(),key=selection.surveyKey(ssid),country="";
   if(selection.needsCountry(key)){
    region.select(underlay.getNetworkHandle(),surveyPath(),ssid,mode);
    if(region.needsProbe()){
     if(region.country().isEmpty()){surveyResult="";publishObservation("checking");}
     if(countryProbe==null)probeCountry(selection,underlay,ssid,revision,mode);
     return;
    }
    country=region.country();
   }else{
    cancelCountryProbe();region.clear();surveyResult="";
   }
   boolean restart=false;
   synchronized(selection){
    if(!surveyCurrent(request,revision)||mode!=selection.modeRevision()||!ssid.equals(currentSSID())
      ||!key.equals(selection.surveyKey(ssid))||!links.equals(connectivity.getLinkProperties(underlay)))return;
    switchToken=selection.proposeSurvey(selection.beginSurvey(),key,country,surveyPath());
    if(switchToken!=0&&verifying){
     // No live session has been published yet. Invalidate the old readiness
     // callback and start the corrected scenario with a fresh lifecycle epoch.
     try{selection.commitReconnect(switchToken);}catch(Exception failure){abortSwitch();throw failure;}
     switchToken=0;
     restart=true;homeObservation=selection.observation(key,country);selectionRevision++;
    }
   }
   if(restart){
    stopCore();
    lifecycle.requestConnection(false);lifecycle.requestConnection(true);enqueue(this::reconcile);
    return;
   }
   if(switchToken==0){
    publishObservation(selection.observation(key,country));return;
   }
   publishObservation("checking");candidateKey=key;candidateSSID=ssid;candidateCountry=country;candidateMode=mode;
   prepareSwitch(request,revision,selection);
  }catch(Exception failure){if(!switching)publishObservation("unknown");}
 }
 private static String lookupCountry(Libbox_ runtime,String dns){
  try{
   JSONObject result=new JSONObject(runtime.probeAndroidUnderlayCountryEvidence(dns,8000));
   String detail="region source="+result.optString("endpoint","none")+" ms="+result.optLong("duration_ms")
     +" failures="+result.optString("attempts","[]");
   event(detail);android.util.Log.i("XDialSurvey",detail);
   return result.optString("code","");
  }catch(Exception unavailable){event("region probe unavailable");return "";}
 }
 private void publishCountry(){
  String country=region.country();
  surveyResult=country.isEmpty()?"网络地区未查到，保留场景":"网络地区："+country;
 }
 private void probeCountry(MobileSelection selection,Network network,String ssid,long revision,long mode)throws Exception{
  Libbox_ probe=Libbox.new_(null);bindProtector(probe,network);
  probe.setNetworkInterfaces(sessionInterfaces);probe.setDefaultInterface(sessionInterface,sessionInterfaceIndex);
  String dns=sessionDNS;countryProbe=probe;
  countryWorker.execute(()->{
   final String result=lookupCountry(probe,dns);
   enqueue(()->{
    if(countryProbe!=probe){return;}countryProbe=null;
    if(!stopRequested&&(coreReady||verifying)&&network.equals(underlay)&&revision==observedNetworkRevision.get()&&mode==selection.modeRevision()&&ssid.equals(currentSSID())){
     region.select(network.getNetworkHandle(),surveyPath(),ssid,mode);
     region.record(result);publishCountry();surveySession();
    }
   });
  });
 }
 private boolean switchCurrent(long request,long epoch,long networkRevision){
  return coreReady&&coreEpoch==epoch&&surveyCurrent(request,networkRevision);
 }
 private boolean surveyCurrent(long request,long networkRevision){
  return !destroyed&&!stopRequested&&active&&core!=null&&(coreReady||verifying)
   &&switchRequests.get()==request&&observedNetworkRevision.get()==networkRevision;
 }
 private void switchScenario(long request,String target){
  if(request!=switchRequests.get()||stopRequested||destroyed)return;
  abortSwitch();
  if(core==null||!coreReady||settingUp){state="请等待连接就绪后选择场景";return;}
  try{
   MobileSelection selection=MobileSelection.get(this);switchToken=selection.proposeConnected(target);clearObservation();
   if(switchToken==0){selectionRevision++;state="已连接 · 手动选择";return;}
   prepareSwitch(request,observedNetworkRevision.get(),selection);
  }catch(Exception failure){abortSwitch();if(!stopRequested)state="场景准备失败 · 原连接继续使用";}
 }
 private void prepareSwitch(long request,long revision,MobileSelection selection){
  try{
   // A no-op above leaves the drain timer intact; a real candidate first
   // retires the retained source so only two generations can own leases.
   if(retireSwitch!=null){retireSwitch.cancel(false);retireSwitch=null;}
   core.retireCommittedSwitch();
   String profile=selection.candidate(switchToken);
   if(!VpnAccounts.forScenario(profile,new JSONObject(profile).getString("active_scenario_id")).optString("required").isEmpty()){
    abortSwitch();state="请先登录目标场景的 VPN 账号，原连接继续使用";return;
   }
   if(core.androidSwitchRequiresReconnect(profile)){
    if(!switchCurrent(request,coreEpoch,revision)||!candidateCurrent(selection)){abortSwitch();return;}
    String target=new JSONObject(profile).getString("active_scenario_id");
    selection.commitReconnect(switchToken);switchToken=0;selectionRevision++;noticeSession.reconnect(target);
    state="线路身份变化，正在重新连接";stopCore();
    if(tunnel!=null){tunnel.close();tunnel=null;}logTunnelOwnership("switch-reconnect");
    if(stopRequested){state="未连接";finish();return;}
    // Same connection intent, new session: stale callbacks of the old epoch are ignored.
    lifecycle.requestConnection(false);lifecycle.requestConnection(true);reconcile();return;
   }
   final long epoch=coreEpoch;switching=true;
   state="正在准备场景 · 原连接继续使用";logTunnelOwnership("switch-preparing");
   CompanySeed.seedRules(this,profile);
   core.prepareAndroidSwitch(profile,sessionDNS,getNoBackupFilesDir().getAbsolutePath(),sessionInterfaces,sessionInterface,sessionInterfaceIndex,sessionResolver);
   awaitSwitch(request,epoch,revision,profile,SystemClock.elapsedRealtime()+30000);
  }catch(Exception failure){
   abortSwitch();
   if(core==null){if(stopRequested){state="未连接";finish();}else finishProblem(HomeProblem.Kind.SCENE,"场景重新连接失败，请重试");}
   else if(!stopRequested)state="场景准备失败 · 原连接继续使用";
  }
 }
 private void awaitSwitch(long request,long epoch,long revision,String profile,long deadline){
  if(!switchCurrent(request,epoch,revision)){abortSwitch();if(!stopRequested)state="场景准备已取消 · 原连接继续使用";return;}
  checkLines(profile,deadline,true,(ready,probeError)->{
   try{
    MobileSelection selection=MobileSelection.get(this);
    if(!switchCurrent(request,epoch,revision)||!candidateCurrent(selection))throw new java.io.InterruptedIOException("Stale observation");
    if(probeError!=null)throw probeError;
    if(!ready){
     if(SystemClock.elapsedRealtime()>=deadline)throw new java.io.IOException("Candidate readiness timeout");
     switchRefresh=worker.schedule(()->awaitSwitch(request,epoch,revision,profile,deadline),500,TimeUnit.MILLISECONDS);return;
    }
    JSONObject committedProfile=new JSONObject(profile);
    selection.commitConnected(switchToken,core);
    runningScenario(committedProfile,true);
    switchToken=0;switching=false;switchRefresh=null;selectionRevision++;state="已连接";event("场景切换完成");logTunnelOwnership("switch-committed");
    if(candidateKey!=null){publishObservation(selection.observation(candidateKey,candidateCountry));candidateKey=null;}
    final Libbox_ committed=core;
    retireSwitch=worker.schedule(()->{retireSwitch=null;if(core==committed)try{committed.retireCommittedSwitch();logTunnelOwnership("switch-retired");}catch(Exception error){finishProblem(HomeProblem.Kind.SCENE,"场景清理异常，请重新连接");}},1,TimeUnit.SECONDS);
    String dns=sessionDNS,base=getNoBackupFilesDir().getAbsolutePath();
    probes.execute(()->{try{android.util.Log.i("XDialRuleRefresh",committed.refreshAndroidRuleSets(profile,dns,base));}catch(Exception ignored){}});
   }catch(MobileSelection.SelectionRollbackException failure){finishProblem(HomeProblem.Kind.SCENE,"场景保存异常，请重新连接");}
   catch(Exception failure){abortSwitch();if(!stopRequested)state="场景切换失败 · 原连接继续使用";}
  });
 }
 private void abortSwitch(){
  if(candidateKey!=null&&coreReady&&!stopRequested&&candidateSSID.equals(currentSSID())){
   try{
    String reason=MobileSelection.get(this).observation(candidateKey,candidateCountry);
    if(reason.startsWith("suggest:"))publishObservation("failed:"+reason.substring(8));
   }catch(Exception ignored){}
  }
  candidateKey=null;
  if(switchRefresh!=null){switchRefresh.cancel(false);switchRefresh=null;}
  if(switchToken!=0){
   if(core!=null)try{core.abortPreparedSwitch();}catch(Exception ignored){}
   try{MobileSelection.get(this).abortConnected(switchToken);}catch(Exception ignored){}
   switchToken=0;
  }
  switching=false;
 }
 private void diagnose(){
  try{
   JSONObject facts=core==null?new JSONObject():new JSONObject(core.diagnostics());JSONObject safe=new JSONObject();
   for(String key:new String[]{"running","gvisor_compiled","tun_fd_ready","line_health"})safe.put(key,facts.opt(key));
   if(core!=null)safe.put("routed_traffic",new JSONObject(core.trafficTotals()));
   safe.put("session_kind",settingUp?"setup":"traffic");safe.put("preparation_protected_sockets",preparationSockets);safe.put("protected_sockets",protectedSockets.get());safe.put("protection_failures",protectionFailures.get());
   safe.put("lifecycle",new JSONObject(lifecycle.snapshot()));android.util.Log.i("XDialDiagnostics",safe.toString());
  }catch(Exception ignored){}
 }
 private void cancelCountryProbe(){
  if(countryProbe!=null){countryProbe.cancelPreparation();countryProbe=null;}
 }
 private void stopCore(){
  verifying=false;cancelCountryProbe();
  connectedSince=0;
  if(coreReady&&!destroyed&&!stopRequested)showNotice(Notice.CONNECTING);
  trafficSource=null;
  coreReady=false;abortSwitch();sessionResolver=null;
  if(retireSwitch!=null){retireSwitch.cancel(false);retireSwitch=null;}
  if(statusRefresh!=null){statusRefresh.cancel(false);statusRefresh=null;}
  tailscaleStatus="";
  if(core!=null){Libbox_ previous=core;core=null;try{previous.stop();}catch(Exception ignored){}}
  try{MobileSelection.get(this).connected(false);}catch(Exception ignored){}
 }
 private void cleanup(){
  noticeSession.end();
  if(surveyTick!=null){surveyTick.cancel(false);surveyTick=null;}
  connectedNetwork=null;observedPath="";coreEpoch=0;
  if(importTimeout!=null){mainHandler.removeCallbacks(importTimeout);importTimeout=null;}
  stopWaitingForVpnRelease();
  lifecycle.requestConnection(false);if(retry!=null){retry.cancel(false);retry=null;}
  if(watching){try{connectivity.unregisterNetworkCallback(networks);}catch(Exception ignored){}watching=false;}
  stopWatchingScreen();
  stopCore();
  if(tunnel!=null){try{tunnel.close();}catch(Exception ignored){}tunnel=null;}
  logTunnelOwnership("released");
  wifiName.clear();region.clear();clearObservation();underlay=null;links=null;attemptUnderlay.clear();capabilities=null;active=false;settingUp=false;setupLine="";tailscaleStatus="";setupMessage="";probeResult="";
  OnlineProfileImport completed=profileImport;profileImport=null;importNetwork=null;importLinks=null;if(completed!=null)completed.complete();
 }
 private void logTunnelOwnership(String phase){
  if((getApplicationInfo().flags&android.content.pm.ApplicationInfo.FLAG_DEBUGGABLE)==0)return;
  int count=0;String[] descriptors=new java.io.File("/proc/self/fd").list();
  if(descriptors==null)return;
  for(String descriptor:descriptors)try{
   String target=android.system.Os.readlink("/proc/self/fd/"+descriptor);
   if(target.equals("/dev/tun")||target.equals("/dev/net/tun"))count++;
  }catch(Exception ignored){}
  android.util.Log.i("XDialLifecycle","phase="+phase+" tun_descriptors="+count);
 }
 private static String describe(Exception error){
  String message=error.getMessage();return message==null?"":Libbox.describeFailure(message);
 }
 /** Every failed attempt is recorded, including the ones that are retried. */
 private static void recordFailure(String message,String detail){
  android.util.Log.w("XDialFailure",message+(detail.isEmpty()?"":": "+detail));if(!detail.isEmpty())event(detail);
 }
 private void finishProblem(HomeProblem.Kind kind,String message){finishProblem(kind,message,"");}
 private void finishProblem(HomeProblem.Kind kind,String message,String detail){
  if(noticeSession.end())ConnectionAlerts.disconnected(this,false);
  if(!settingUp&&profileImport==null){homeProblem=new HomeProblem(kind,message,detail);event(kind.title);}
  state=message;finish();
 }
 private void finish(){showNotice(Notice.STOPPING);try{cleanup();}finally{removeNotification();stopSelf();}}
 private void cancelPreparation(){stopRequested=true;showNotice(Notice.STOPPING);OnlineProfileImport request=profileImport;if(request!=null){request.cancelled=true;}switchRequests.incrementAndGet();Libbox_ preparing=core;if(preparing!=null)preparing.cancelPreparation();}
 @Override public void onRevoke(){if(noticeSession.end()){ConnectionAlerts.disconnected(this,true);}cancelPreparation();enqueue(()->{finishProblem(HomeProblem.Kind.VPN,"VPN 授权已撤销");});}
 @Override public void onDestroy(){noticeSession.end();destroyed=true;cancelPreparation();readiness.shutdownNow();countryWorker.shutdownNow();probes.shutdownNow();worker.execute(this::cleanup);worker.shutdown();super.onDestroy();}
}
