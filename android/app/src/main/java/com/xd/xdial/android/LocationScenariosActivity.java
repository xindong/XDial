package com.xd.xdial.android;

import android.Manifest;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.content.res.Configuration;
import android.location.Location;
import android.location.LocationListener;
import android.location.LocationManager;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.provider.Settings;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.Switch;
import android.widget.Toast;
import org.json.JSONArray;
import org.json.JSONObject;

public final class LocationScenariosActivity extends LocalizedActivity {
 private final Handler handler=new Handler(Looper.getMainLooper());
 private final Runnable timeout=()->failed();
 private LocationManager manager;
 private LocationListener pending;
 private LinearLayout content;
 private SettingsForm form;
 private String t(String chinese,String english){return AppLanguage.english(this)?english:chinese;}
 private boolean granted(String permission){return checkSelfPermission(permission)==PackageManager.PERMISSION_GRANTED;}
 private void appSettings(){startActivity(new Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS,Uri.parse("package:"+getPackageName())));}

 @Override protected void onCreate(Bundle state){
  super.onCreate(state);
  manager=getSystemService(LocationManager.class);
  boolean dark=(getResources().getConfiguration().uiMode&Configuration.UI_MODE_NIGHT_MASK)==Configuration.UI_MODE_NIGHT_YES;
  ScrollView scroll=new ScrollView(this);scroll.setFitsSystemWindows(true);scroll.setBackgroundColor(dark?0xff1d292d:0xffedf1f2);
  content=new LinearLayout(this);content.setOrientation(LinearLayout.VERTICAL);
  int inset=Math.round(16*getResources().getDisplayMetrics().density);content.setPadding(inset,0,inset,inset);
  scroll.addView(content);setContentView(scroll);form=new SettingsForm(content,dark);
 }
 @Override protected void onResume(){super.onResume();render();}
 @Override protected void onPause(){cancel();super.onPause();}
 @Override public void onRequestPermissionsResult(int request,String[] permissions,int[] results){
  super.onRequestPermissionsResult(request,permissions,results);render();
 }
 private JSONArray choices() throws Exception {return MobileSelection.get(this).snapshot().getJSONArray("choices");}
 private void render(){
  content.removeAllViews();
  String title=t("地点场景","Location scenarios");form.navigation(title,t("设置","Settings"),this::finish);
  LinearLayout group=form.group(title);
  Switch toggle=form.toggle(group,t("按地点切换场景","Switch scenarios by location"));
  boolean enabled=Places.enabled(this);toggle.setChecked(enabled);
  toggle.setOnCheckedChangeListener((button,on)->{cancel();Places.setEnabled(this,on);render();});
  form.foot(getString(R.string.place_disclosure));
  boolean fine=granted(Manifest.permission.ACCESS_FINE_LOCATION);
  boolean locationAvailable=manager!=null&&(manager.isProviderEnabled(LocationManager.GPS_PROVIDER)||manager.isProviderEnabled(LocationManager.NETWORK_PROVIDER));
  if(enabled){
   if(!fine){
    form.foot(t("保存地点需要精确位置，大致位置不够。如果没有弹出授权提示，请打开应用权限设置。","Saving a place needs precise location, not approximate. If no permission prompt appears, open app permissions."));
    form.action(group,t("允许使用精确位置","Allow precise location"),()->requestPermissions(new String[]{Manifest.permission.ACCESS_COARSE_LOCATION,Manifest.permission.ACCESS_FINE_LOCATION},1));
    form.action(group,t("打开应用权限设置","Open app permissions"),this::appSettings);
   }else if(Build.VERSION.SDK_INT>=29&&!granted(Manifest.permission.ACCESS_BACKGROUND_LOCATION)){
    form.foot(t("仍可保存地点。若要在后台匹配，请在位置权限中选择「始终允许」。","You can still save a place. To match in the background, choose Allow all the time in location permissions."));
    form.action(group,t("设置后台位置权限","Configure background location"),()->{
     if(Build.VERSION.SDK_INT==29)requestPermissions(new String[]{Manifest.permission.ACCESS_BACKGROUND_LOCATION},2);else appSettings();
    });
   }
   if(!locationAvailable)form.action(group,t("打开系统定位设置","Open device location settings"),()->startActivity(new Intent(Settings.ACTION_LOCATION_SOURCE_SETTINGS)));
  }
  if(pending!=null)form.action(group,t("正在获取精确位置… 取消","Waiting for an accurate location… Cancel"),()->{cancel();render();});
  try{
   JSONArray scenarios=choices();
   if(enabled&&scenarios.length()==0)form.foot(t("没有可用场景。","No eligible scenarios."));
   for(int index=0;index<scenarios.length();index++){
    JSONObject scenario=scenarios.getJSONObject(index);String id=scenario.getString("id");boolean saved=Places.has(this,id);
    if(!enabled&&!saved)continue;
    LinearLayout row=form.group(scenario.getString("name"));
    if(saved)form.action(row,t("移除地点","Remove place"),()->{Places.remove(this,id);render();});
    else form.action(row,t("使用当前位置","Use current location"),()->saveHere(id)).setEnabled(fine&&locationAvailable&&pending==null);
   }
  }catch(Exception unavailable){form.foot(t("无法读取场景。","Could not load scenarios."));}
 }
 private void saveHere(String id){
  if(pending!=null)return;
  pending=new LocationListener(){
   @Override public void onLocationChanged(Location fix){
    if(pending!=this||!Places.fresh(fix))return;
    try{
     JSONArray scenarios=choices();boolean eligible=false;
     for(int index=0;index<scenarios.length();index++)if(id.equals(scenarios.getJSONObject(index).getString("id"))){eligible=true;break;}
     if(eligible&&Places.enabled(LocationScenariosActivity.this)&&granted(Manifest.permission.ACCESS_FINE_LOCATION))Places.save(LocationScenariosActivity.this,id,fix);
    }catch(IllegalArgumentException rejected){return;}catch(Exception unavailable){failed();return;}
    cancel();render();
   }
   @Override public void onProviderDisabled(String provider){}
   @Override public void onProviderEnabled(String provider){}
   @Override public void onStatusChanged(String provider,int status,Bundle extras){}
  };
  try{
   for(String provider:new String[]{LocationManager.GPS_PROVIDER,LocationManager.NETWORK_PROVIDER})if(manager.isProviderEnabled(provider))manager.requestLocationUpdates(provider,1000,0,pending,Looper.getMainLooper());
   handler.postDelayed(timeout,30000);render();
  }catch(SecurityException|IllegalArgumentException unavailable){failed();}
 }
 private void cancel(){
  handler.removeCallbacks(timeout);
  if(pending!=null){try{manager.removeUpdates(pending);}catch(SecurityException ignored){}pending=null;}
 }
 private void failed(){cancel();render();Toast.makeText(this,t("未能获取精确位置，请检查定位设置后重试。","No accurate fix. Check location settings and try again."),Toast.LENGTH_LONG).show();}
}
