package com.xd.xdial.android;

import android.content.Context;
import android.location.Location;
import android.location.LocationListener;
import android.location.LocationManager;
import android.os.Bundle;
import android.os.Looper;
import java.util.HashSet;

final class PlaceMonitor implements LocationListener {
 private final Context context;
 private final LocationManager manager;
 private final HashSet<String> registered=new HashSet<>();
 PlaceMonitor(Context context){this.context=context.getApplicationContext();manager=context.getSystemService(LocationManager.class);}
 synchronized void reconcile(boolean eligible){
  if(!eligible||manager==null||!Places.enabled(context)||!Places.allowed(context)||!Places.any(context)){close();return;}
  boolean enabled=false;
  for(String provider:new String[]{LocationManager.GPS_PROVIDER,LocationManager.NETWORK_PROVIDER}){
   try{
    if(!manager.isProviderEnabled(provider))continue;
    enabled=true;if(registered.contains(provider))continue;
    manager.requestLocationUpdates(provider,30000L,0f,this,Looper.getMainLooper());registered.add(provider);
   }catch(IllegalArgumentException|SecurityException unavailable){}
  }
  if(!enabled)close();
 }
 synchronized void close(){if(manager!=null&&!registered.isEmpty()){try{manager.removeUpdates(this);}catch(SecurityException ignored){}registered.clear();}Places.clear();}
 @Override public synchronized void onLocationChanged(Location location){if(!registered.isEmpty()&&Places.enabled(context)&&Places.allowed(context))Places.accept(location);}
 @Override public void onProviderDisabled(String provider){}
 @Override public void onProviderEnabled(String provider){}
 @Override public void onStatusChanged(String provider,int status,Bundle extras){}
}
